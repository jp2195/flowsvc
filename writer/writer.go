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
// Each retry is made on a new connection: ClickHouse restarting, or anything
// else that breaks the old one, is something the Writer recovers from.
//
// While an insert runs, however long it takes, the Writer keeps telling
// JetStream that every message it holds is still in progress, so none is
// redelivered meanwhile.
//
// What deduplication cannot cover is a redelivery of messages whose insert
// committed: they come back grouped differently, under a different token,
// and those rows are stored twice. It takes a writer that dies between its
// insert and its acks, or one cut off from NATS for longer than the
// consumer's AckWait.
//
// Replicas scale out by sharing the consumer; nothing else is coordinated.
package writer

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/proto"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/jp2195/flowsvc/deploy/clickhouse"
	flowv1 "github.com/jp2195/flowsvc/proto/flow/v1"
	"github.com/jp2195/netkit/redact"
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
	// MaxMessages flushes a block once it holds this many messages, however
	// few rows they carry. JetStream stops delivering once the consumer's
	// MaxAckPending messages are out, so a writer that waited for rows alone
	// would sit idle until MaxWait whenever batches are small, as they are
	// with many exporters. Default: a quarter of the consumer's
	// MaxAckPending, so that several replicas can each hold a block; no
	// limit when the consumer has none.
	MaxMessages int
	// FetchSize is the most messages asked for per fetch. Default 100.
	FetchSize int
	// RetryMin and RetryMax bound the backoff between attempts to insert a
	// block. Defaults 500ms and 30s.
	RetryMin, RetryMax time.Duration
	// KeepAlive is how often JetStream is told, during an insert, that the
	// messages held are still in progress. Default: a third of the
	// consumer's AckWait.
	KeepAlive time.Duration
	// ObserveInsert, if set, is called after each committed insert with its
	// row count and duration. It must not block.
	ObserveInsert func(rows int, d time.Duration)
}

func (c *Config) defaults(cons jetstream.ConsumerConfig) {
	if c.MaxMessages <= 0 {
		c.MaxMessages = math.MaxInt
		if cons.MaxAckPending > 0 {
			c.MaxMessages = max(cons.MaxAckPending/4, 1)
		}
	}
	if c.KeepAlive <= 0 {
		c.KeepAlive = 20 * time.Second
		if cons.AckWait > 0 {
			c.KeepAlive = max(cons.AckWait/3, time.Millisecond)
		}
	}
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

// Dialer opens a connection to ClickHouse that is ready to insert on. It is
// called again after every failed insert, so it is also where to check that
// the database is still the one expected (see CheckSchema).
type Dialer func(ctx context.Context) (*ch.Client, error)

// Writer is one writer replica. It is not safe for concurrent use, Stats and
// Ready excepted: run one per process, and scale out with processes.
type Writer struct {
	cons jetstream.Consumer
	dial Dialer
	ch   *ch.Client // nil until the first insert, and after a failed one
	cfg  Config

	blk     *block
	msgs    []jetstream.Msg // the messages in blk
	seqs    []uint64        // their stream sequences
	held    map[uint64]int  // stream sequence to index in msgs
	started time.Time       // when the first message of the open block arrived
	fetched []jetstream.Msg // received and not yet in blk

	failingSince atomic.Int64 // Unix nanoseconds; 0 while inserts succeed

	rows, batches, inserts, insertErrors, malformed atomic.Uint64

	// lostAck, set by tests only, turns a committed insert into a reported
	// failure: the case of an insert that landed whose answer never arrived.
	lostAck func() bool
}

// New returns a Writer reading cons and inserting over connections from
// dial, which it closes itself.
func New(cons jetstream.Consumer, dial Dialer, cfg Config) *Writer {
	var cc jetstream.ConsumerConfig
	if info := cons.CachedInfo(); info != nil {
		cc = info.Config
	}
	cfg.defaults(cc)
	return &Writer{cons: cons, dial: dial, cfg: cfg, blk: newBlock(), held: map[uint64]int{}}
}

// Ready is an error while the open block's inserts are failing. It is safe
// to call from any goroutine.
func (w *Writer) Ready(context.Context) error {
	if since := w.failingSince.Load(); since != 0 {
		return fmt.Errorf("writer: inserts have been failing since %s", time.Unix(0, since).UTC().Format(time.RFC3339))
	}
	return nil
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
	defer w.disconnect()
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
		due := len(w.msgs) > 0 && time.Since(w.started) >= w.cfg.MaxWait
		if w.full() || due {
			w.flush(ctx)
		}
	}
	return ctx.Err()
}

// full reports whether the open block should be inserted without waiting.
func (w *Writer) full() bool {
	return w.blk.rows >= w.cfg.MaxRows || len(w.msgs) >= w.cfg.MaxMessages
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
	// All of the fetch is taken in before any of it is written, so that an
	// insert's keep-alive covers the messages still waiting behind it.
	for m := range batch.Messages() {
		w.fetched = append(w.fetched, m)
	}
	fetchErr := batch.Error()
	for len(w.fetched) > 0 {
		m := w.fetched[0]
		w.fetched = w.fetched[1:]
		w.add(m)
		// One fetch can carry far more than a block; flush as soon as it
		// is full, so a block overshoots MaxRows by one batch at most.
		if w.full() {
			w.flush(ctx)
			if ctx.Err() != nil {
				return nil // abandon naks what is left
			}
		}
	}
	if fetchErr != nil && !errors.Is(fetchErr, jetstream.ErrNoMessages) &&
		!errors.Is(fetchErr, context.DeadlineExceeded) && ctx.Err() == nil {
		return fmt.Errorf("writer: fetch: %w", fetchErr)
	}
	return nil
}

// add puts one message's rows in the open block.
func (w *Writer) add(m jetstream.Msg) {
	meta, err := m.Metadata()
	if err != nil {
		_ = m.Term()
		w.malformed.Add(1)
		return
	}
	if i, ok := w.held[meta.Sequence.Stream]; ok {
		// Redelivered while its rows were waiting here (MaxWait longer than
		// AckWait, or NATS out of reach for a while). The newer delivery is
		// the one to ack.
		w.msgs[i] = m
		return
	}
	var fb flowv1.FlowBatch
	if err := fb.UnmarshalVT(m.Data()); err != nil {
		// Redelivering it would fail the same way, forever.
		_ = m.Term()
		w.malformed.Add(1)
		return
	}
	if len(w.msgs) == 0 {
		w.started = time.Now()
	}
	w.blk.add(&fb)
	w.held[meta.Sequence.Stream] = len(w.msgs)
	w.msgs = append(w.msgs, m)
	w.seqs = append(w.seqs, meta.Sequence.Stream)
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

// flush inserts the open block, retrying it whole until it commits, then
// acks its messages. If ctx is done first the block stays open, for abandon.
func (w *Writer) flush(ctx context.Context) {
	if w.blk.rows > 0 {
		stop := w.keepAlive()
		ok := w.insertRetrying(ctx)
		stop()
		if !ok {
			return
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
}

// keepAlive tells JetStream, every KeepAlive until stop is called, that the
// messages of the open block and those fetched behind it are in progress.
// Nothing else may touch either until stop returns.
func (w *Writer) keepAlive() (stop func()) {
	quit, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		t := time.NewTicker(w.cfg.KeepAlive)
		defer t.Stop()
		for {
			select {
			case <-quit:
				return
			case <-t.C:
			}
			for _, m := range w.msgs {
				_ = m.InProgress()
			}
			for _, m := range w.fetched {
				_ = m.InProgress()
			}
		}
	}()
	return func() { close(quit); <-done }
}

// insertRetrying inserts the open block until it commits. It reports false
// if ctx was done first.
func (w *Writer) insertRetrying(ctx context.Context) bool {
	token := w.token()
	backoff := w.cfg.RetryMin
	for attempt := 1; ; attempt++ {
		start := time.Now()
		err := w.insert(ctx, token)
		if err == nil {
			if w.cfg.ObserveInsert != nil {
				w.cfg.ObserveInsert(w.blk.rows, time.Since(start))
			}
			if attempt > 1 {
				slog.Info("insert recovered", "rows", w.blk.rows, "attempts", attempt)
			}
			w.failingSince.Store(0)
			return true
		}
		// Whatever went wrong, the next attempt starts from a new
		// connection. ch-go never repairs a broken one, and against the
		// backoff a dial costs nothing.
		w.disconnect()
		if ctx.Err() != nil {
			return false
		}
		w.insertErrors.Add(1)
		w.failingSince.CompareAndSwap(0, start.UnixNano())
		// As text: ch-go's errors print a stack trace as slog formats them.
		slog.Warn("insert failed; retrying", "err", redact.Err(err).Error(), "rows", w.blk.rows,
			"messages", len(w.msgs), "attempt", attempt, "retry_in", backoff)
		select {
		case <-ctx.Done():
			return false
		case <-time.After(backoff):
		}
		backoff = min(backoff*2, w.cfg.RetryMax)
	}
}

// disconnect closes the ClickHouse connection, if there is one. The next
// insert dials.
func (w *Writer) disconnect() {
	if w.ch != nil {
		_ = w.ch.Close()
		w.ch = nil
	}
}

// insert makes one attempt at inserting the open block, dialing if there is
// no connection.
func (w *Writer) insert(ctx context.Context, token string) error {
	if w.ch == nil {
		c, err := w.dial(ctx)
		if err != nil {
			return err
		}
		w.ch = c
	}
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
	return err
}

func (w *Writer) clear() {
	w.blk.reset()
	clear(w.msgs)
	w.msgs = w.msgs[:0]
	w.seqs = w.seqs[:0]
	clear(w.held)
}

// abandon naks every message held, so they are redelivered now rather than
// after AckWait.
func (w *Writer) abandon() {
	for _, m := range w.msgs {
		_ = m.Nak()
	}
	for _, m := range w.fetched {
		_ = m.Nak()
	}
	w.fetched = nil
	w.clear()
}
