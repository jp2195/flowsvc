package collector

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/jp2195/flowsvc/decode"
	"github.com/jp2195/flowsvc/internal/flowgen"
	"github.com/jp2195/flowsvc/mapping"
	flowv1 "github.com/jp2195/flowsvc/proto/flow/v1"
	"github.com/jp2195/flowsvc/sink"
)

// Addresses and AS numbers come from the documentation ranges (RFC 5737,
// RFC 3849, RFC 5398).

var t0 = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

// fakePublisher keeps a copy of every batch, or refuses with err.
type fakePublisher struct {
	mu      sync.Mutex
	batches []*flowv1.FlowBatch
	err     error
}

func (f *fakePublisher) Publish(b *flowv1.FlowBatch) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.batches = append(f.batches, proto.Clone(b).(*flowv1.FlowBatch))
	return nil
}

func (f *fakePublisher) got() []*flowv1.FlowBatch {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]*flowv1.FlowBatch(nil), f.batches...)
}

func newCollector(pub Publisher, mod func(*Config)) *Collector {
	cfg := Config{
		Templates: decode.NewTemplates(), Sampling: mapping.NewSampling(nil),
		Registry: NewRegistry(0), Publisher: pub,
	}
	if mod != nil {
		mod(&cfg)
	}
	return New(cfg)
}

func genFlows(n int) []flowgen.Flow {
	fs := make([]flowgen.Flow, n)
	for i := range fs {
		fs[i] = flowgen.Flow{
			Src: netip.MustParseAddr("198.51.100.7"), Dst: netip.MustParseAddr("203.0.113.9"),
			SrcPort: uint16(1024 + i), DstPort: 443, Proto: 6,
			Bytes: 1500, Packets: 1, Start: t0.Add(-time.Second), End: t0,
			InIf: 10, OutIf: 20, SrcAS: 64496, DstAS: 64511,
		}
	}
	return fs
}

// feed sends an exporter's templates and n flows from src through p.
func feed(p *Pipeline, e *flowgen.Exporter, src string, n int, at time.Time) {
	from := netip.AddrPortFrom(netip.MustParseAddr(src), 40000)
	if tmpl := e.Templates(at); tmpl != nil {
		p.Handle(Datagram{Data: tmpl, Src: from, Received: at})
	}
	for _, dg := range e.Data(at, genFlows(n), 25) {
		p.Handle(Datagram{Data: dg, Src: from, Received: at})
	}
}

func countRecords(bs []*flowv1.FlowBatch) int {
	n := 0
	for _, b := range bs {
		n += len(b.Records)
	}
	return n
}

// TestBatchesFillThenAge: batches go out at MaxRecords, and the remainder
// once it is MaxAge old; every flow is in exactly one batch, scaled by the
// rate the exporter announced.
func TestBatchesFillThenAge(t *testing.T) {
	pub := &fakePublisher{}
	c := newCollector(pub, nil)
	p := c.NewPipeline()
	feed(p, &flowgen.Exporter{Protocol: flowgen.IPFIX, Domain: 5, SamplingInterval: 100}, "192.0.2.1", 2500, t0)

	if got := pub.got(); len(got) != 2 || len(got[0].Records) != 1000 || len(got[1].Records) != 1000 {
		t.Fatalf("after 2500 flows: %d batches of %d; want two full ones", len(got), countRecords(got))
	}
	p.Tick(t0.Add(100 * time.Millisecond)) // too young
	if len(pub.got()) != 2 {
		t.Fatal("a batch younger than MaxAge was flushed")
	}
	p.Tick(t0.Add(200 * time.Millisecond))
	got := pub.got()
	if len(got) != 3 || len(got[2].Records) != 500 {
		t.Fatalf("after MaxAge: %d batches, last of %d; want a third of 500", len(got), len(got[len(got)-1].Records))
	}
	ports := map[uint32]bool{}
	for _, b := range got {
		if netip.AddrFrom16([16]byte(b.ExporterIp)).Unmap().String() != "192.0.2.1" || b.ObservationDomainId != 5 {
			t.Errorf("batch from %x domain %d", b.ExporterIp, b.ObservationDomainId)
		}
		for _, r := range b.Records {
			if r.Bytes != 150_000 || r.SamplingRate != 100 || r.TimeReceivedNs != uint64(t0.UnixNano()) {
				t.Fatalf("record %v: want 1500 bytes ×100 and the receive time", r)
			}
			ports[r.SrcPort] = true
		}
	}
	if len(ports) != 2500 {
		t.Errorf("%d distinct flows in the batches, want 2500 (each exactly once)", len(ports))
	}
	if s := c.Stats(); s.Flows != 2500 || s.Batches != 3 || s.Datagrams != 101 {
		t.Errorf("stats = %+v", s)
	}
}

// TestBatchesAreKeyedByExporterAndDomain: one batch never mixes exporters
// or observation domains.
func TestBatchesAreKeyedByExporterAndDomain(t *testing.T) {
	pub := &fakePublisher{}
	p := newCollector(pub, nil).NewPipeline()
	feed(p, &flowgen.Exporter{Protocol: flowgen.IPFIX, Domain: 1}, "192.0.2.1", 3, t0)
	feed(p, &flowgen.Exporter{Protocol: flowgen.IPFIX, Domain: 2}, "192.0.2.1", 4, t0)
	feed(p, &flowgen.Exporter{Protocol: flowgen.NetFlowV9, Domain: 1}, "2001:db8::1", 5, t0)
	p.Flush(t0)
	sizes := map[string]int{}
	for _, b := range pub.got() {
		a := netip.AddrFrom16([16]byte(b.ExporterIp)).Unmap().String()
		sizes[a+"/"+string(rune('0'+b.ObservationDomainId))] = len(b.Records)
	}
	want := map[string]int{"192.0.2.1/1": 3, "192.0.2.1/2": 4, "2001:db8::1/1": 5}
	if len(sizes) != 3 {
		t.Fatalf("batches %v, want %v", sizes, want)
	}
	for k, v := range want {
		if sizes[k] != v {
			t.Errorf("batch %s: %d records, want %d", k, sizes[k], v)
		}
	}
}

// TestAllowlist: a source outside the list is dropped before decoding, so
// it reaches neither the template store nor the registry.
func TestAllowlist(t *testing.T) {
	pub := &fakePublisher{}
	templates := decode.NewTemplates()
	c := newCollector(pub, func(cfg *Config) {
		cfg.Templates = templates
		cfg.Allow = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24"), netip.MustParsePrefix("2001:db8::/32")}
	})
	p := c.NewPipeline()
	feed(p, &flowgen.Exporter{Protocol: flowgen.IPFIX}, "198.51.100.1", 10, t0) // outside
	feed(p, &flowgen.Exporter{Protocol: flowgen.IPFIX}, "192.0.2.9", 10, t0)    // inside
	p.Flush(t0)
	if s := c.Stats(); s.NotAllowed != 2 || s.Flows != 10 {
		t.Errorf("stats = %+v; want the outsider's 2 datagrams dropped, the insider's 10 flows kept", s)
	}
	if n := templates.Exporter(netip.MustParseAddr("198.51.100.1")); n != 0 {
		t.Errorf("the disallowed source has %d templates stored", n)
	}
	for _, e := range c.cfg.Registry.Snapshot(nil) {
		if e.Addr.String() == "198.51.100.1" {
			t.Error("the disallowed source is in the registry")
		}
	}
}

// TestRegistry: the registry records each exporter's protocol, counts,
// templates, sampling rate, missing templates and decode errors.
func TestRegistry(t *testing.T) {
	pub := &fakePublisher{}
	templates := decode.NewTemplates()
	c := newCollector(pub, func(cfg *Config) { cfg.Templates = templates })
	p := c.NewPipeline()
	from := netip.AddrPortFrom(netip.MustParseAddr("192.0.2.1"), 40000)
	e := &flowgen.Exporter{Protocol: flowgen.IPFIX, SamplingInterval: 64}
	// Data before templates: missing, then the templates, then data.
	early := e.Data(t0, genFlows(3), 25)[0]
	p.Handle(Datagram{Data: early, Src: from, Received: t0})
	p.Handle(Datagram{Data: e.Templates(t0), Src: from, Received: t0})
	for _, dg := range e.Data(t0.Add(time.Second), genFlows(7), 25) {
		p.Handle(Datagram{Data: dg, Src: from, Received: t0.Add(time.Second)})
	}
	p.Handle(Datagram{Data: []byte{0, 9, 0, 1}, Src: from, Received: t0.Add(2 * time.Second)}) // truncated v9

	if by := c.Stats().DecodeErrorsBy; by[decode.ProtocolNetFlowV9] != 1 || by[decode.ProtocolIPFIX] != 0 {
		t.Errorf("decode errors by protocol = %v, want one for NetFlow v9", by)
	}
	snap := c.cfg.Registry.Snapshot(templates)
	if len(snap) != 1 {
		t.Fatalf("snapshot %+v", snap)
	}
	got := snap[0]
	if got.Protocol != "netflow_v9" { // the last datagram claimed v9
		t.Errorf("protocol %q, want the latest datagram's", got.Protocol)
	}
	if got.Packets != 4 || got.Flows != 7 || got.TemplatesMissing != 1 || got.DecodeErrors != 1 ||
		got.Templates != 3 || got.SamplingRate != 64 ||
		!got.FirstSeen.Equal(t0) || !got.LastSeen.Equal(t0.Add(2*time.Second)) {
		t.Errorf("exporter = %+v", got)
	}
	// The miss was the first datagram's; later ones, with their templates,
	// leave its time alone.
	if got.LastTemplateMiss == nil || !got.LastTemplateMiss.Equal(t0) {
		t.Errorf("last template miss %v, want %s", got.LastTemplateMiss, t0)
	}
	late := e.Data(t0.Add(3*time.Second), genFlows(1), 25)[0]
	other := &flowgen.Exporter{Protocol: flowgen.IPFIX, Domain: 9}
	p.Handle(Datagram{Data: late, Src: from, Received: t0.Add(3 * time.Second)})
	p.Handle(Datagram{Data: other.Data(t0.Add(4*time.Second), genFlows(1), 25)[0], Src: from, Received: t0.Add(4 * time.Second)})
	if got := c.cfg.Registry.Snapshot(nil)[0]; got.TemplatesMissing != 2 || got.LastTemplateMiss == nil ||
		!got.LastTemplateMiss.Equal(t0.Add(4*time.Second)) {
		t.Errorf("after a second miss: %d missing, last %v", got.TemplatesMissing, got.LastTemplateMiss)
	}
	if never := NewRegistry(0).Snapshot(nil); len(never) != 0 {
		t.Errorf("empty registry: %+v", never)
	}
}

func TestRegistryIsBounded(t *testing.T) {
	pub := &fakePublisher{}
	c := newCollector(pub, func(cfg *Config) { cfg.Registry = NewRegistry(2) })
	p := c.NewPipeline()
	for _, src := range []string{"192.0.2.1", "192.0.2.2", "192.0.2.3"} {
		feed(p, &flowgen.Exporter{Protocol: flowgen.IPFIX}, src, 2, t0)
	}
	p.Flush(t0)
	if n := len(c.cfg.Registry.Snapshot(nil)); n != 2 || c.cfg.Registry.Untracked() != 2 {
		t.Errorf("registry holds %d, untracked %d; want 2 and the third's 2 datagrams", n, c.cfg.Registry.Untracked())
	}
	if s := c.Stats(); s.Flows != 6 || countRecords(pub.got()) != 6 {
		t.Errorf("an untracked exporter's flows must still be published: stats %+v", s)
	}
}

// TestOpenBatchesAreBounded: flushed batches leave the pipeline, and at
// MaxOpen the open ones are flushed before another opens, so senders
// varying their observation domain cannot grow it without limit.
func TestOpenBatchesAreBounded(t *testing.T) {
	pub := &fakePublisher{}
	c := newCollector(pub, func(cfg *Config) { cfg.MaxOpen = 3 })
	p := c.NewPipeline()
	for d := range uint32(10) {
		feed(p, &flowgen.Exporter{Protocol: flowgen.IPFIX, Domain: d}, "192.0.2.1", 2, t0)
		if p.Open() > 3 {
			t.Fatalf("%d batches open with MaxOpen 3", p.Open())
		}
	}
	p.Tick(t0.Add(time.Second))
	if p.Open() != 0 {
		t.Errorf("%d batches still open after every one aged out", p.Open())
	}
	if n := countRecords(pub.got()); n != 20 || c.Stats().OpenLimitFlushes == 0 {
		t.Errorf("%d of 20 records published, %d limit flushes", n, c.Stats().OpenLimitFlushes)
	}
	if len(p.spare) > maxSpare {
		t.Errorf("%d spare batches kept, bound %d", len(p.spare), maxSpare)
	}
}

// TestBackpressureDropsAndContinues: a refused batch is counted and
// dropped, and the pipeline carries on reusing its records.
func TestBackpressureDropsAndContinues(t *testing.T) {
	pub := &fakePublisher{err: sink.ErrBackpressure}
	c := newCollector(pub, nil)
	p := c.NewPipeline()
	feed(p, &flowgen.Exporter{Protocol: flowgen.IPFIX}, "192.0.2.1", 1500, t0)
	p.Flush(t0)
	if s := c.Stats(); s.BackpressureBatches != 2 || s.BackpressureFlows != 1500 || s.Batches != 0 {
		t.Errorf("stats = %+v", s)
	}
	pub.mu.Lock()
	pub.err = nil
	pub.mu.Unlock()
	feed(p, &flowgen.Exporter{Protocol: flowgen.IPFIX}, "192.0.2.1", 10, t0)
	p.Flush(t0)
	if got := pub.got(); len(got) != 1 || len(got[0].Records) != 10 {
		t.Errorf("after backpressure eased: %d batches of %d records; want one of 10", len(got), countRecords(got))
	}

	pub.err = errors.New("nats: connection closed")
	feed(p, &flowgen.Exporter{Protocol: flowgen.IPFIX}, "192.0.2.1", 5, t0)
	p.Flush(t0)
	if s := c.Stats(); s.PublishErrorBatches != 1 || s.PublishErrorFlows != 5 {
		t.Errorf("publish error: stats = %+v", s)
	}
}

// TestOverSockets runs the pipeline behind real sockets: datagrams sent
// over UDP come out as batches, the remainder flushed by the socket's tick.
func TestOverSockets(t *testing.T) {
	pub := &fakePublisher{}
	c := newCollector(pub, func(cfg *Config) { cfg.MaxAge = 50 * time.Millisecond })
	socks, err := Listen(context.Background(), ListenConfig{Addr: "127.0.0.1:0", Sockets: 2})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	for _, s := range socks {
		p := c.NewPipeline()
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = s.Run(ctx, ReadConfig{Tick: 10 * time.Millisecond, OnTick: p.Tick}, p.Handle)
			p.Flush(time.Now())
		}()
	}
	conn, err := net.DialUDP("udp4", nil, net.UDPAddrFromAddrPort(socks[0].LocalAddr()))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	e := &flowgen.Exporter{Protocol: flowgen.NetFlowV9, SamplingInterval: 10}
	now := time.Now()
	if _, err := conn.Write(e.Templates(now)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond) // templates before data, as an exporter sends them
	for _, dg := range e.Data(now, genFlows(1234), 30) {
		if _, err := conn.Write(dg); err != nil {
			t.Fatal(err)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for countRecords(pub.got()) < 1234 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	wg.Wait()
	if n := countRecords(pub.got()); n != 1234 {
		t.Errorf("%d records published from 1234 flows sent (stats %+v)", n, c.Stats())
	}
}

// BenchmarkHandle measures the pipeline per flow on IPFIX: decode, map and
// batch, with publishing a no-op.
func BenchmarkHandle(b *testing.B) {
	c := newCollector(PublisherFunc(func(*flowv1.FlowBatch) error { return nil }), nil)
	p := c.NewPipeline()
	from := netip.AddrPortFrom(netip.MustParseAddr("192.0.2.1"), 40000)
	e := &flowgen.Exporter{Protocol: flowgen.IPFIX, SamplingInterval: 100}
	p.Handle(Datagram{Data: e.Templates(t0), Src: from, Received: t0})
	dg := e.Data(t0, genFlows(25), 25)[0]
	b.ReportAllocs()
	for b.Loop() {
		p.Handle(Datagram{Data: dg, Src: from, Received: t0})
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*25), "ns/flow")
	b.ReportMetric(float64(testing.AllocsPerRun(100, func() { p.Handle(Datagram{Data: dg, Src: from, Received: t0}) }))/25, "allocs/flow")
}

// PublisherFunc adapts a function to Publisher, for tests.
type PublisherFunc func(*flowv1.FlowBatch) error

func (f PublisherFunc) Publish(b *flowv1.FlowBatch) error { return f(b) }
