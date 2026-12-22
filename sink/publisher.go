package sink

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	flowv1 "github.com/jp2195/flowsvc/proto/flow/v1"
)

// ErrBackpressure is returned by Publish when MaxPending batches, or
// MaxPendingBytes of them, are already waiting for their ack. The batch was not published. The
// collector drops it and counts it rather than wait: blocking would stop
// it reading its sockets, and the kernel would drop datagrams instead,
// uncounted.
var ErrBackpressure = errors.New("sink: too many batches awaiting ack")

// ErrExporterIP rejects a batch whose exporter_ip is not 16 bytes.
var ErrExporterIP = errors.New("sink: batch exporter_ip must be 16 bytes")

// Config configures a Publisher.
type Config struct {
	// CollectorID names this collector in subjects, message IDs and
	// FlowBatch.collector_id. See ValidCollectorID.
	CollectorID string
	// BootID distinguishes this run of the collector from earlier ones, so
	// batch_seq can restart at 1 without its message IDs colliding with
	// the last run's inside the duplicate window. Default: random.
	BootID string
	// MaxPending is the most batches awaiting their ack at once. Default
	// 16,384: with many exporters batches are small and numerous, and
	// MaxPendingBytes is what bounds memory.
	MaxPending int
	// MaxPendingBytes is the most encoded bytes awaiting their ack at once.
	// Default 64 MiB, about 5 s of flows at 100,000 a second.
	MaxPendingBytes int64
	// AckTimeout is how long a batch may wait for its ack before it counts
	// as failed. Default 10s.
	AckTimeout time.Duration
	// ObserveAck, if set, is called with each acked batch's publish-to-ack
	// latency, from the NATS client's goroutine. It must not block.
	ObserveAck func(time.Duration)
}

// Stats are a Publisher's counters since it started.
type Stats struct {
	// Published batches were handed to the NATS client.
	Published uint64
	// Acked batches were stored by JetStream; Duplicates of them had a
	// message ID it had already stored, and were not stored twice.
	Acked, Duplicates uint64
	// Failed batches got an error or no ack within AckTimeout; FailedFlows
	// are the flows in them. JetStream may have stored one whose ack was
	// lost, so this counts what may be missing.
	Failed, FailedFlows uint64
	// Backpressure counts batches Publish refused with ErrBackpressure.
	Backpressure uint64
}

type pending struct {
	start time.Time
	buf   *[]byte
	flows int
}

// Publisher publishes FlowBatches to FLOWS asynchronously. It is safe for
// concurrent use; every socket goroutine of a collector shares one, so
// batch_seq counts across them.
type Publisher struct {
	js  jetstream.JetStream
	cfg Config

	seq  atomic.Uint64
	bufs sync.Pool // *[]byte, returned once JetStream has answered

	mu       sync.Mutex
	inflight map[*nats.Msg]pending
	bytes    int64 // encoded size of everything in inflight

	published, acked, duplicates, failed, failedFlows, backpressure atomic.Uint64
}

// NewPublisher returns a Publisher sending over nc.
func NewPublisher(nc *nats.Conn, cfg Config) (*Publisher, error) {
	if err := ValidCollectorID(cfg.CollectorID); err != nil {
		return nil, err
	}
	if cfg.BootID == "" {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			return nil, fmt.Errorf("sink: boot ID: %w", err)
		}
		cfg.BootID = hex.EncodeToString(b[:])
	}
	if cfg.MaxPending <= 0 {
		cfg.MaxPending = 16_384
	}
	if cfg.MaxPendingBytes <= 0 {
		cfg.MaxPendingBytes = 64 << 20
	}
	if cfg.AckTimeout <= 0 {
		cfg.AckTimeout = 10 * time.Second
	}
	p := &Publisher{cfg: cfg, inflight: make(map[*nats.Msg]pending)}
	js, err := jetstream.New(nc,
		// Publish enforces MaxPending itself, without waiting. The client's
		// own limit, which stalls the caller, is set well above it so that
		// it never does.
		jetstream.WithPublishAsyncMaxPending(cfg.MaxPending+1024),
		jetstream.WithPublishAsyncTimeout(cfg.AckTimeout),
		jetstream.WithPublishAsyncAckHandler(p.onAck),
		jetstream.WithPublishAsyncErrHandler(p.onErr),
	)
	if err != nil {
		return nil, fmt.Errorf("sink: %w", err)
	}
	p.js = js
	return p, nil
}

// Publish sets the batch's collector_id and batch_seq, marshals it and
// publishes it without waiting for the ack. It never blocks: with MaxPending
// batches or MaxPendingBytes already in flight it returns ErrBackpressure at
// once.
//
// The batch is free for the caller to reuse when Publish returns.
func (p *Publisher) Publish(b *flowv1.FlowBatch) error {
	p.mu.Lock()
	full := p.bytes >= p.cfg.MaxPendingBytes
	p.mu.Unlock()
	if full || p.js.PublishAsyncPending() >= p.cfg.MaxPending {
		p.backpressure.Add(1)
		return ErrBackpressure
	}
	exporter, ok := netip.AddrFromSlice(b.ExporterIp)
	if !ok || len(b.ExporterIp) != 16 {
		return ErrExporterIP
	}
	seq := p.seq.Add(1)
	b.CollectorId = p.cfg.CollectorID
	b.BatchSeq = seq

	// The bytes stay with the NATS client, which may resend them, until
	// JetStream answers; only then does the buffer go back to the pool.
	buf := p.buffer(b.SizeVT())
	if _, err := b.MarshalToSizedBufferVT(*buf); err != nil {
		p.bufs.Put(buf)
		return fmt.Errorf("sink: marshal: %w", err)
	}
	msg := &nats.Msg{
		Subject: Subject(p.cfg.CollectorID, exporter),
		Data:    *buf,
		Header: nats.Header{jetstream.MsgIDHeader: []string{
			p.cfg.CollectorID + "-" + p.cfg.BootID + "-" + strconv.FormatUint(seq, 10),
		}},
	}
	p.mu.Lock()
	p.inflight[msg] = pending{start: time.Now(), buf: buf, flows: len(b.Records)}
	p.bytes += int64(len(*buf))
	p.mu.Unlock()
	if _, err := p.js.PublishMsgAsync(msg); err != nil {
		if _, ok := p.take(msg); ok {
			p.failed.Add(1)
		}
		return fmt.Errorf("sink: publish: %w", err)
	}
	p.published.Add(1)
	return nil
}

// buffer returns a pooled buffer of length n.
func (p *Publisher) buffer(n int) *[]byte {
	if v, ok := p.bufs.Get().(*[]byte); ok && cap(*v) >= n {
		*v = (*v)[:n]
		return v
	}
	b := make([]byte, n)
	return &b
}

// take removes msg from the in-flight set and returns its buffer to the
// pool. It reports whether msg was in flight, so a message JetStream
// answers twice is counted once, and how many flows it held.
func (p *Publisher) take(msg *nats.Msg) (flows int, ok bool) {
	p.mu.Lock()
	e, ok := p.inflight[msg]
	if ok {
		delete(p.inflight, msg)
		p.bytes -= int64(len(*e.buf))
	}
	p.mu.Unlock()
	if ok {
		p.bufs.Put(e.buf)
	}
	return e.flows, ok
}

func (p *Publisher) onAck(_ jetstream.JetStream, msg *nats.Msg, ack *jetstream.PubAck) {
	p.mu.Lock()
	e, ok := p.inflight[msg]
	p.mu.Unlock()
	if _, was := p.take(msg); !was {
		return
	}
	p.acked.Add(1)
	if ack != nil && ack.Duplicate {
		p.duplicates.Add(1)
	}
	if ok && p.cfg.ObserveAck != nil {
		p.cfg.ObserveAck(time.Since(e.start))
	}
}

func (p *Publisher) onErr(_ jetstream.JetStream, msg *nats.Msg, _ error) {
	if flows, ok := p.take(msg); ok {
		p.failed.Add(1)
		p.failedFlows.Add(uint64(flows))
	}
}

// Pending reports how many batches await their ack.
func (p *Publisher) Pending() int { return p.js.PublishAsyncPending() }

// Flush waits until every published batch has been acked or has failed,
// or ctx is done.
func (p *Publisher) Flush(ctx context.Context) error {
	select {
	case <-p.js.PublishAsyncComplete():
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Stats returns the counters.
func (p *Publisher) Stats() Stats {
	return Stats{
		Published: p.published.Load(), Acked: p.acked.Load(), Duplicates: p.duplicates.Load(),
		Failed: p.failed.Load(), FailedFlows: p.failedFlows.Load(), Backpressure: p.backpressure.Load(),
	}
}
