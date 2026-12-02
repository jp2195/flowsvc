package collector

import (
	"errors"
	"net/netip"
	"sync/atomic"
	"time"

	"github.com/jp2195/flowsvc/decode"
	"github.com/jp2195/flowsvc/mapping"
	flowv1 "github.com/jp2195/flowsvc/proto/flow/v1"
	"github.com/jp2195/flowsvc/sink"
)

// Publisher sends a finished batch. *sink.Publisher is one; it must return
// at once, and the batch is the caller's again when it does.
type Publisher interface {
	Publish(*flowv1.FlowBatch) error
}

// Config is what every pipeline of one collector shares.
type Config struct {
	Templates *decode.Templates
	Sampling  *mapping.Sampling
	Registry  *Registry
	Publisher Publisher
	// Allow, if not empty, is the only sources accepted; datagrams from
	// anywhere else are dropped before they are decoded, so they can reach
	// neither the template and sampling stores nor the registry.
	Allow []netip.Prefix
	// MaxRecords flushes a batch at this many records. Default 1000.
	MaxRecords int
	// MaxAge flushes a batch this long after its first record. Default
	// 200ms.
	MaxAge time.Duration
	// MaxOpen bounds the batches one pipeline holds open at once, one per
	// exporter and observation domain with records waiting. A sender
	// varying its observation domain, or forged sources without an
	// allowlist, would otherwise grow them without limit. At the bound,
	// every open batch is flushed before another opens. Default 4096.
	MaxOpen int
	// ObserveBatch, if set, is called with each published batch's record
	// count, from the pipeline's goroutine. It must not block.
	ObserveBatch func(records int)
}

// Drop reasons, the label of the dropped counters.
const (
	DropNotAllowed          = "not_allowed"
	DropDecodeError         = "decode_error"
	DropPublishBackpressure = "publish_backpressure"
	DropPublishError        = "publish_error"
)

// Collector holds the shared state of one collector process and its
// counters. Each socket gets its own Pipeline from it.
type Collector struct {
	cfg Config

	datagrams, flows, batches              atomic.Uint64
	notAllowed, decodeErrors               atomic.Uint64
	backpressureBatches, backpressureFlows atomic.Uint64
	publishErrorBatches, publishErrorFlows atomic.Uint64
	openLimitFlushes                       atomic.Uint64
	decodeErrorsBy                         [decode.ProtocolSFlowV5 + 1]atomic.Uint64
}

// New returns a Collector.
func New(cfg Config) *Collector {
	if cfg.MaxRecords <= 0 {
		cfg.MaxRecords = 1000
	}
	if cfg.MaxAge <= 0 {
		cfg.MaxAge = 200 * time.Millisecond
	}
	if cfg.MaxOpen <= 0 {
		cfg.MaxOpen = 4096
	}
	if cfg.Registry == nil {
		cfg.Registry = NewRegistry(0)
	}
	for i, p := range cfg.Allow {
		cfg.Allow[i] = p.Masked()
	}
	return &Collector{cfg: cfg}
}

// Stats are a collector's counters since it started.
type Stats struct {
	Datagrams, Flows, Batches uint64
	// Dropped datagrams: from a source not allowed, or that did not decode.
	NotAllowed, DecodeErrors uint64
	// Dropped batches, and the flows in them: refused by the publisher for
	// backpressure, or failed.
	BackpressureBatches, BackpressureFlows uint64
	PublishErrorBatches, PublishErrorFlows uint64
	// OpenLimitFlushes counts the times a pipeline reached MaxOpen open
	// batches and flushed them all early.
	OpenLimitFlushes uint64
	// DecodeErrorsBy splits DecodeErrors by the protocol whose decoder
	// rejected the datagram (decode.ProtocolUnknown: none would take it).
	DecodeErrorsBy map[decode.Protocol]uint64
}

// Stats returns the counters.
func (c *Collector) Stats() Stats {
	s := Stats{
		Datagrams: c.datagrams.Load(), Flows: c.flows.Load(), Batches: c.batches.Load(),
		NotAllowed: c.notAllowed.Load(), DecodeErrors: c.decodeErrors.Load(),
		BackpressureBatches: c.backpressureBatches.Load(), BackpressureFlows: c.backpressureFlows.Load(),
		PublishErrorBatches: c.publishErrorBatches.Load(), PublishErrorFlows: c.publishErrorFlows.Load(),
		OpenLimitFlushes: c.openLimitFlushes.Load(),
		DecodeErrorsBy:   map[decode.Protocol]uint64{},
	}
	for p := range c.decodeErrorsBy {
		s.DecodeErrorsBy[decode.Protocol(p)] = c.decodeErrorsBy[p].Load()
	}
	return s
}

// allowed reports whether a may send to this collector.
func (c *Collector) allowed(a netip.Addr) bool {
	if len(c.cfg.Allow) == 0 {
		return true
	}
	for _, p := range c.cfg.Allow {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// batchKey is what a FlowBatch shares: one exporter, one observation domain.
type batchKey struct {
	exporter netip.Addr
	domain   uint32
}

type openBatch struct {
	key     batchKey
	b       flowv1.FlowBatch
	n       int // records in use; b.Records keeps spare ones past n
	started time.Time
}

// maxSpare bounds the flushed batches a pipeline keeps for reuse, records
// and all.
const maxSpare = 64

// Pipeline decodes, maps and batches the datagrams of one socket. It is
// not safe for concurrent use: one per socket goroutine, which calls
// Handle for each datagram and Tick on the socket's tick.
type Pipeline struct {
	c      *Collector
	dec    *decode.Decoder
	mapper *mapping.Mapper
	// open holds only batches with records waiting: a batch leaves it when
	// it is flushed, and goes to spare for reuse.
	open  map[batchKey]*openBatch
	spare []*openBatch
}

// NewPipeline returns a pipeline for one socket.
func (c *Collector) NewPipeline() *Pipeline {
	return &Pipeline{
		c:      c,
		dec:    decode.NewDecoder(c.cfg.Templates),
		mapper: mapping.New(c.cfg.Sampling),
		open:   make(map[batchKey]*openBatch),
	}
}

// Handle takes one datagram through decode and mapping into its exporter's
// batch, and publishes the batch once it is full.
func (p *Pipeline) Handle(d Datagram) {
	c := p.c
	src := d.Src.Addr()
	if !c.allowed(src) {
		c.notAllowed.Add(1)
		return
	}
	c.datagrams.Add(1)
	e := c.cfg.Registry.get(src, d.Received)
	if e != nil {
		e.lastSeen.Store(d.Received.UnixNano())
		e.packets.Add(1)
		e.bytes.Add(uint64(len(d.Data)))
	}
	pkt, err := p.dec.Decode(src, d.Data)
	if err != nil {
		c.decodeErrors.Add(1)
		var de *decode.Error
		proto := decode.ProtocolUnknown
		if errors.As(err, &de) && int(de.Protocol) < len(c.decodeErrorsBy) {
			proto = de.Protocol
		}
		c.decodeErrorsBy[proto].Add(1)
		if e != nil {
			e.decodeErrors.Add(1)
			if proto != decode.ProtocolUnknown {
				e.protocol.Store(uint32(proto))
			}
		}
		return
	}
	if e != nil {
		e.protocol.Store(uint32(pkt.Protocol))
		if pkt.TemplatesMissing > 0 {
			e.templatesMiss.Add(uint64(pkt.TemplatesMissing))
			e.lastTemplateMiss.Store(d.Received.UnixNano())
		}
	}
	if len(pkt.Options) > 0 {
		c.cfg.Sampling.Learn(src, pkt.ObservationDomain, pkt.Options)
	}
	if len(pkt.Records) == 0 {
		return
	}
	key := batchKey{exporter: src, domain: pkt.ObservationDomain}
	recv := uint64(d.Received.UnixNano())
	var ob *openBatch
	var rate uint32
	for i := range pkt.Records {
		if ob == nil {
			ob = p.batch(key, d.Received)
		}
		if ob.n == len(ob.b.Records) {
			ob.b.Records = append(ob.b.Records, new(flowv1.FlowRecord))
		}
		r := ob.b.Records[ob.n]
		p.mapper.Map(r, pkt, &pkt.Records[i], src, recv)
		rate = r.SamplingRate
		ob.n++
		if ob.n >= c.cfg.MaxRecords {
			p.flush(ob, d.Received)
			ob = nil
		}
	}
	c.flows.Add(uint64(len(pkt.Records)))
	if e != nil {
		e.flows.Add(uint64(len(pkt.Records)))
		e.samplingRate.Store(rate)
	}
}

// batch returns key's open batch, opening one -- from spare if it can --
// when there is none. At MaxOpen it first flushes every open batch.
func (p *Pipeline) batch(key batchKey, now time.Time) *openBatch {
	if ob := p.open[key]; ob != nil {
		return ob
	}
	if len(p.open) >= p.c.cfg.MaxOpen {
		p.c.openLimitFlushes.Add(1)
		p.Flush(now)
	}
	var ob *openBatch
	if n := len(p.spare); n > 0 {
		ob, p.spare = p.spare[n-1], p.spare[:n-1]
	} else {
		ob = &openBatch{}
	}
	ob.key = key
	a := key.exporter.As16()
	ob.b.ExporterIp = append(ob.b.ExporterIp[:0], a[:]...)
	ob.b.ObservationDomainId = key.domain
	ob.started = now
	p.open[key] = ob
	return ob
}

// Tick flushes every batch older than MaxAge.
func (p *Pipeline) Tick(now time.Time) {
	for _, ob := range p.open {
		if now.Sub(ob.started) >= p.c.cfg.MaxAge {
			p.flush(ob, now)
		}
	}
}

// Flush publishes every open batch, however young: for shutdown.
func (p *Pipeline) Flush(now time.Time) {
	for _, ob := range p.open {
		p.flush(ob, now)
	}
}

// Open reports how many batches the pipeline holds open.
func (p *Pipeline) Open() int { return len(p.open) }

// flush publishes ob, closes it and keeps it, record structs included, for
// reuse while there is room in spare.
// A refused batch is dropped and counted: waiting would stop this socket's
// reads, and the kernel would then drop datagrams uncounted.
func (p *Pipeline) flush(ob *openBatch, now time.Time) {
	c := p.c
	all := ob.b.Records
	ob.b.Records = all[:ob.n]
	ob.b.ReceivedAtNs = uint64(now.UnixNano())
	err := c.cfg.Publisher.Publish(&ob.b)
	n := uint64(ob.n)
	ob.b.Records = all
	ob.n = 0
	delete(p.open, ob.key)
	if len(p.spare) < maxSpare {
		p.spare = append(p.spare, ob)
	}
	switch {
	case err == nil:
		c.batches.Add(1)
		if c.cfg.ObserveBatch != nil {
			c.cfg.ObserveBatch(int(n))
		}
	case errors.Is(err, sink.ErrBackpressure):
		c.backpressureBatches.Add(1)
		c.backpressureFlows.Add(n)
	default:
		c.publishErrorBatches.Add(1)
		c.publishErrorFlows.Add(n)
	}
}
