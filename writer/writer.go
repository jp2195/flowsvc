// Package writer moves flow batches from the FLOWS stream into ClickHouse.
//
// A Writer pulls FlowBatch messages from the shared durable consumer,
// gathers them into one columnar block of up to MaxRows rows or MaxWait of
// waiting, inserts the block into flows.ingest over ClickHouse's native
// protocol, and acks the messages only once the insert has committed.
//
// A failed insert is retried whole, with the same block and the same
// insert_deduplication_token, so a retry of an insert that in fact landed is
// stored once (flows.raw keeps a deduplication window for exactly this).
// While it retries, the Writer tells JetStream the messages are still in
// progress, so they are not redelivered to another replica meanwhile.
//
// What deduplication cannot cover: a writer that dies after its insert
// commits and before its acks reach JetStream. The messages are redelivered,
// probably grouped differently, under a different token, and those rows are
// stored twice. That window is the time between insert and ack.
//
// Replicas scale out by sharing the consumer; nothing else is coordinated.
package writer

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/proto"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/jp2195/flowsvc/deploy/clickhouse"
	flowv1 "github.com/jp2195/flowsvc/proto/flow/v1"
)

// Config tunes a Writer. Zero values take the defaults below.
type Config struct {
	// Database holds flows.ingest. Default clickhouse.Database ("flows").
	Database string
	// MaxRows flushes a block once it holds this many rows. Default 50,000.
	MaxRows int
	// MaxWait flushes a block this long after its first message arrived,
	// however few rows it holds. Default 1s.
	MaxWait time.Duration
	// FetchSize is the most messages asked for per fetch. Default 100.
	FetchSize int
	// RetryMin and RetryMax bound the backoff between attempts to insert a
	// block. Defaults 500ms and 30s.
	RetryMin, RetryMax time.Duration
	// ObserveInsert, if set, is called after each committed insert with its
	// row count and duration. It must not block.
	ObserveInsert func(rows int, d time.Duration)
}

func (c *Config) defaults() {
	if c.Database == "" {
		c.Database = clickhouse.Database
	}
	if c.MaxRows <= 0 {
		c.MaxRows = 50_000
	}
	if c.MaxWait <= 0 {
		c.MaxWait = time.Second
	}
	if c.FetchSize <= 0 {
		c.FetchSize = 100
	}
	if c.RetryMin <= 0 {
		c.RetryMin = 500 * time.Millisecond
	}
	if c.RetryMax <= 0 {
		c.RetryMax = 30 * time.Second
	}
}

// Stats are a Writer's counters since it started.
type Stats struct {
	// Rows and Batches committed to ClickHouse, in Inserts inserts.
	Rows, Batches, Inserts uint64
	// InsertErrors counts failed insert attempts; each is retried.
	InsertErrors uint64
	// Malformed batches could not be decoded and were terminated: JetStream
	// will not redeliver them.
	Malformed uint64
}

// ErrSchemaVersion is returned by CheckSchema when the database is not the
// shape this binary writes.
var ErrSchemaVersion = errors.New("writer: schema version mismatch")

// ErrDictionaries is returned by CheckSchema when a dictionary every insert
// needs cannot be read.
var ErrDictionaries = errors.New("writer: dictionaries unavailable")

// CheckSchema refuses a database whose schema_version is not
// clickhouse.ExpectedSchemaVersion, so a writer never inserts into columns
// it does not expect.
func CheckSchema(ctx context.Context, c *ch.Client, db string) error {
	var v proto.ColUInt32
	err := c.Do(ctx, ch.Query{
		Body:   "SELECT max(version) FROM " + db + ".schema_version",
		Result: proto.Results{{Name: "max(version)", Data: &v}},
	})
	if err != nil {
		return fmt.Errorf("writer: read %s.schema_version: %w", db, err)
	}
	if v.Rows() != 1 || v.Row(0) != clickhouse.ExpectedSchemaVersion {
		got := "none"
		if v.Rows() == 1 {
			got = strconv.FormatUint(uint64(v.Row(0)), 10)
		}
		return fmt.Errorf("%w: %s.schema_version is %s, this writer needs %d",
			ErrSchemaVersion, db, got, clickhouse.ExpectedSchemaVersion)
	}
	// Every insert looks up the three dictionaries ingest_mv uses. One that
	// cannot load (roles.sql not applied, so neither its user nor the
	// writer's grant exists) would fail every insert; better to say so now.
	var ok proto.ColUInt8
	err = c.Do(ctx, ch.Query{
		Body: "SELECT toUInt8(1) AS ok WHERE " +
			"dictGetOrDefault('" + db + ".rib_dict', 'origin_as', toIPv6('::'), toUInt32(0)) >= 0 AND " +
			"length(dictGetOrDefault('" + db + ".prefixes_dict', 'site', toIPv6('::'), '')) >= 0 AND " +
			"length(dictGetOrDefault('" + db + ".devices_dict', 'name', tuple(toIPv6('::')), '')) >= 0",
		Result: proto.Results{{Name: "ok", Data: &ok}},
	})
	if err != nil {
		return fmt.Errorf("%w: the dictionaries ingest_mv uses do not load (is roles.sql applied?): %w", ErrDictionaries, err)
	}
	return nil
}

// Writer is one writer replica. It is not safe for concurrent use: run one
// per process, and scale out with processes.
type Writer struct {
	cons jetstream.Consumer
	ch   *ch.Client
	cfg  Config

	blk     *block
	msgs    []jetstream.Msg
	seqs    []uint64
	started time.Time // when the first message of the open block arrived

	rows, batches, inserts, insertErrors, malformed atomic.Uint64

	// lostAck, set by tests only, turns a committed insert into a reported
	// failure: the case of an insert that landed whose answer never arrived.
	lostAck func() bool
}

// New returns a Writer reading cons and inserting through c.
func New(cons jetstream.Consumer, c *ch.Client, cfg Config) *Writer {
	cfg.defaults()
	return &Writer{cons: cons, ch: c, cfg: cfg, blk: newBlock()}
}

// Stats returns the counters.
func (w *Writer) Stats() Stats {
	return Stats{
		Rows: w.rows.Load(), Batches: w.batches.Load(), Inserts: w.inserts.Load(),
		InsertErrors: w.insertErrors.Load(), Malformed: w.malformed.Load(),
	}
}

// Run writes until ctx is done. On return, messages of a block that was not
// committed are nak'd so another replica picks them up at once.
func (w *Writer) Run(ctx context.Context) error {
	defer w.abandon()
	for ctx.Err() == nil {
		wait := w.cfg.MaxWait
		if len(w.msgs) > 0 {
			wait = max(time.Until(w.started.Add(w.cfg.MaxWait)), 0)
		}
		if wait > 0 {
			if err := w.fetch(ctx, wait); err != nil {
				return err
			}
		}
		full := w.blk.rows >= w.cfg.MaxRows
		due := len(w.msgs) > 0 && time.Since(w.started) >= w.cfg.MaxWait
		if full || due {
			if err := w.flush(ctx); err != nil {
				return err
			}
		}
	}
	return ctx.Err()
}

// fetchPoll caps one fetch. A JetStream fetch returns early only once it
// has FetchSize messages, and it does not watch ctx, so an uncapped wait
// would sit on a few messages, and hold up shutdown, for all of MaxWait.
const fetchPoll = 100 * time.Millisecond

// fetch adds the messages that arrive within wait (at most fetchPoll) to the
// open block.
func (w *Writer) fetch(ctx context.Context, wait time.Duration) error {
	// A fetch shorter than 10ms is refused by the client; the block is
	// flushed a few milliseconds late instead.
	wait = min(max(wait, 10*time.Millisecond), fetchPoll)
	batch, err := w.cons.Fetch(w.cfg.FetchSize, jetstream.FetchMaxWait(wait))
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("writer: fetch: %w", err)
	}
	for m := range batch.Messages() {
		var fb flowv1.FlowBatch
		if err := fb.UnmarshalVT(m.Data()); err != nil {
			// Redelivering it would fail the same way, forever.
			_ = m.Term()
			w.malformed.Add(1)
			continue
		}
		meta, err := m.Metadata()
		if err != nil {
			_ = m.Term()
			w.malformed.Add(1)
			continue
		}
		if len(w.msgs) == 0 {
			w.started = time.Now()
		}
		w.blk.add(&fb)
		w.msgs = append(w.msgs, m)
		w.seqs = append(w.seqs, meta.Sequence.Stream)
		// One fetch can carry far more than a block; flush as soon as it
		// is full, so a block overshoots MaxRows by one batch at most.
		if w.blk.rows >= w.cfg.MaxRows {
			if err := w.flush(ctx); err != nil {
				return err
			}
		}
	}
	if err := batch.Error(); err != nil && !errors.Is(err, jetstream.ErrNoMessages) &&
		!errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return fmt.Errorf("writer: fetch: %w", err)
	}
	return nil
}

// token names the open block for deduplication: its first and last stream
// sequence, its message count and a hash of every sequence in it, so two
// blocks share a token only if they hold the same messages.
func (w *Writer) token() string {
	seqs := slices.Sorted(slices.Values(w.seqs)) // delivery order is not the block's identity
	lo, hi := seqs[0], seqs[len(seqs)-1]
	h := fnv.New64a()
	var b [8]byte
	for _, s := range seqs {
		for i := range b {
			b[i] = byte(s >> (8 * i))
		}
		h.Write(b[:])
	}
	return fmt.Sprintf("%d-%d-%d-%016x", lo, hi, len(w.seqs), h.Sum64())
}

// flush inserts the open block, retrying it whole until it commits or ctx
// is done, then acks its messages.
func (w *Writer) flush(ctx context.Context) error {
	if w.blk.rows > 0 {
		token := w.token()
		backoff := w.cfg.RetryMin
		for {
			start := time.Now()
			err := w.ch.Do(ctx, ch.Query{
				// Input.Into would quote "db.ingest" as one name, a table
				// in the default database; the database goes in unquoted.
				Body:  "INSERT INTO " + w.cfg.Database + ".ingest " + w.blk.input.Columns() + " VALUES",
				Input: w.blk.input,
				// The token is what makes a retry safe (see the package
				// doc). insert_deduplicate and
				// deduplicate_blocks_in_dependent_materialized_views are
				// ClickHouse 26.8's defaults, set explicitly so a server
				// profile cannot switch them off; the second carries the
				// token through ingest_mv to raw.
				//
				// async_insert is not the default: 26.2 turned it on. An
				// async insert is buffered on the server, is deduplicated
				// under async_insert_deduplicate (off by default) instead
				// of the token, and returns before its rows are written
				// if a profile sets wait_for_async_insert = 0 -- and the
				// writer acks on return. The writer batches already, so
				// the server's buffer would add only latency.
				Settings: []ch.Setting{
					ch.SettingInt("async_insert", 0),
					{Key: "insert_deduplication_token", Value: token},
					ch.SettingInt("insert_deduplicate", 1),
					ch.SettingInt("deduplicate_blocks_in_dependent_materialized_views", 1),
				},
			})
			if err == nil && w.lostAck != nil && w.lostAck() {
				err = errors.New("writer: test: insert committed, answer lost")
			}
			if err == nil {
				if w.cfg.ObserveInsert != nil {
					w.cfg.ObserveInsert(w.blk.rows, time.Since(start))
				}
				break
			}
			w.insertErrors.Add(1)
			if ctx.Err() != nil {
				return nil // abandon naks the messages
			}
			for _, m := range w.msgs {
				_ = m.InProgress()
			}
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(backoff):
			}
			backoff = min(backoff*2, w.cfg.RetryMax)
		}
	}
	for _, m := range w.msgs {
		_ = m.Ack()
	}
	w.rows.Add(uint64(w.blk.rows))
	w.batches.Add(uint64(len(w.msgs)))
	if w.blk.rows > 0 {
		w.inserts.Add(1)
	}
	w.clear()
	return nil
}

func (w *Writer) clear() {
	w.blk.reset()
	clear(w.msgs)
	w.msgs = w.msgs[:0]
	w.seqs = w.seqs[:0]
}

// abandon naks the open block's messages, so they are redelivered now
// rather than after AckWait.
func (w *Writer) abandon() {
	for _, m := range w.msgs {
		_ = m.Nak()
	}
	w.clear()
}
