package sink

import (
	"context"
	"errors"
	"net/netip"
	"strconv"
	"testing"
	"time"

	"github.com/jp2195/netkit/natsutil/natstest"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/protobuf/proto"

	flowv1 "github.com/jp2195/flowsvc/proto/flow/v1"
)

// Addresses come from the documentation ranges (RFC 5737, RFC 3849).

func a16(s string) []byte {
	a := netip.MustParseAddr(s).As16()
	return a[:]
}

func batch(exporter string, n int) *flowv1.FlowBatch {
	b := &flowv1.FlowBatch{ExporterIp: a16(exporter), ObservationDomainId: 5, ReceivedAtNs: 1_764_513_600_000_000_000}
	for i := range n {
		b.Records = append(b.Records, &flowv1.FlowRecord{
			FlowType: flowv1.FlowType_FLOW_TYPE_IPFIX, Bytes: uint64(1000 + i), Packets: 1,
			SrcAddr: a16("::ffff:198.51.100.7"), DstAddr: a16("2001:db8::9"), SrcPort: uint32(i),
		})
	}
	return b
}

func TestSubjects(t *testing.T) {
	for _, tc := range []struct{ addr, token string }{
		{"192.0.2.1", "192_0_2_1"},
		{"::ffff:192.0.2.1", "192_0_2_1"}, // IPv4-mapped is written as IPv4
		{"2001:db8::1", "2001_db8__1"},
		{"fe80::1%eth0", "fe80__1"}, // zone dropped
	} {
		if got := ExporterToken(netip.MustParseAddr(tc.addr)); got != tc.token {
			t.Errorf("ExporterToken(%s) = %q, want %q", tc.addr, got, tc.token)
		}
	}
	if got := Subject("c-1", netip.MustParseAddr("192.0.2.1")); got != "flows.v1.c-1.192_0_2_1" {
		t.Errorf("Subject = %q", got)
	}
	for _, id := range []string{"", "a.b", "a*", "a>", "a b", "ä", string(make([]byte, 65))} {
		if ValidCollectorID(id) == nil {
			t.Errorf("ValidCollectorID(%q) accepted", id)
		}
	}
	for _, id := range []string{"c1", "edge-01_a", string(make([]byte, 0)) + "x"} {
		if err := ValidCollectorID(id); err != nil {
			t.Errorf("ValidCollectorID(%q) = %v", id, err)
		}
	}
}

func TestEnsureIsIdempotent(t *testing.T) {
	_, js := natstest.RunJSConn(t)
	ctx := context.Background()
	for range 2 {
		if err := Ensure(ctx, js, StreamOpts{MaxBytes: 1 << 30}, ConsumerOpts{}); err != nil {
			t.Fatal(err)
		}
	}
	s, err := js.Stream(ctx, StreamName)
	if err != nil {
		t.Fatal(err)
	}
	c := s.CachedInfo().Config
	if len(c.Subjects) != 1 || c.Subjects[0] != "flows.v1.*.*" || c.Storage != jetstream.FileStorage ||
		c.Retention != jetstream.LimitsPolicy || c.Discard != jetstream.DiscardOld ||
		c.MaxAge != 24*time.Hour || c.MaxBytes != 1<<30 || c.Replicas != 1 || c.Duplicates != DuplicateWindow {
		t.Errorf("stream config as stored = %+v", c)
	}
	cons, err := s.Consumer(ctx, WriterConsumer)
	if err != nil {
		t.Fatal(err)
	}
	cc := cons.CachedInfo().Config
	if cc.AckPolicy != jetstream.AckExplicitPolicy || cc.MaxAckPending != DefaultMaxAckPending || cc.AckWait != 60*time.Second {
		t.Errorf("consumer config as stored = %+v", cc)
	}
}

func newPublisher(t *testing.T, nc *nats.Conn, cfg Config) *Publisher {
	t.Helper()
	if cfg.CollectorID == "" {
		cfg.CollectorID = "c1"
	}
	p, err := NewPublisher(nc, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func flush(t *testing.T, p *Publisher) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := p.Flush(ctx); err != nil {
		t.Fatalf("flush: %v (stats %+v)", err, p.Stats())
	}
}

// TestPublishRoundTrip publishes batches of different sizes from two
// exporters and reads them back through the writer's consumer: subject,
// message ID, collector ID, sequence and every record survive, and reusing
// pooled buffers never corrupts a batch still in flight.
func TestPublishRoundTrip(t *testing.T) {
	nc, js := natstest.RunJSConn(t)
	ctx := context.Background()
	if err := Ensure(ctx, js, StreamOpts{}, ConsumerOpts{}); err != nil {
		t.Fatal(err)
	}
	p := newPublisher(t, nc, Config{CollectorID: "edge-1", BootID: "boot"})

	var want []*flowv1.FlowBatch
	for i := range 20 {
		exp := "192.0.2.1"
		if i%2 == 1 {
			exp = "2001:db8::1"
		}
		b := batch(exp, 1+i*37%200)
		if err := p.Publish(b); err != nil {
			t.Fatal(err)
		}
		want = append(want, proto.Clone(b).(*flowv1.FlowBatch))
	}
	flush(t, p)
	if s := p.Stats(); s.Published != 20 || s.Acked != 20 || s.Failed != 0 || s.Duplicates != 0 {
		t.Fatalf("stats = %+v", s)
	}

	cons, err := js.Consumer(ctx, StreamName, WriterConsumer)
	if err != nil {
		t.Fatal(err)
	}
	msgs, err := cons.Fetch(20, jetstream.FetchMaxWait(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	i := 0
	for m := range msgs.Messages() {
		var got flowv1.FlowBatch
		if err := got.UnmarshalVT(m.Data()); err != nil {
			t.Fatalf("batch %d: %v", i, err)
		}
		w := want[i]
		if !proto.Equal(&got, w) {
			t.Errorf("batch %d differs after the round trip", i)
		}
		if got.BatchSeq != uint64(i+1) || got.CollectorId != "edge-1" {
			t.Errorf("batch %d: seq %d, collector %q", i, got.BatchSeq, got.CollectorId)
		}
		exp, _ := netip.AddrFromSlice(w.ExporterIp)
		if m.Subject() != Subject("edge-1", exp) {
			t.Errorf("batch %d subject %q", i, m.Subject())
		}
		if id := m.Headers().Get(jetstream.MsgIDHeader); id != "edge-1-boot-"+strconv.Itoa(i+1) {
			t.Errorf("batch %d message ID %q", i, id)
		}
		i++
	}
	if i != 20 {
		t.Fatalf("read back %d batches, want 20", i)
	}
}

// TestBootIDPreventsAndCatchesDuplicates: a restarted collector with a new
// boot ID restarts batch_seq without colliding; the same boot ID publishing
// the same sequence again is a duplicate JetStream stores once.
func TestBootIDPreventsAndCatchesDuplicates(t *testing.T) {
	nc, js := natstest.RunJSConn(t)
	ctx := context.Background()
	if err := Ensure(ctx, js, StreamOpts{}, ConsumerOpts{}); err != nil {
		t.Fatal(err)
	}
	first := newPublisher(t, nc, Config{BootID: "one"})
	again := newPublisher(t, nc, Config{BootID: "one"}) // as if the boot ID were reused
	next := newPublisher(t, nc, Config{BootID: "two"})
	for _, p := range []*Publisher{first, again, next} {
		if err := p.Publish(batch("192.0.2.1", 3)); err != nil {
			t.Fatal(err)
		}
		flush(t, p)
	}
	if d := again.Stats().Duplicates; d != 1 {
		t.Errorf("same boot ID, same seq: duplicates = %d, want 1", d)
	}
	if d := next.Stats().Duplicates; d != 0 {
		t.Errorf("new boot ID: duplicates = %d, want 0", d)
	}
	s, _ := js.Stream(ctx, StreamName)
	info, _ := s.Info(ctx)
	if info.State.Msgs != 2 {
		t.Errorf("stream holds %d batches, want 2", info.State.Msgs)
	}
}

// TestBackpressureNeverBlocks: with the server unreachable mid-publish,
// Publish refuses past MaxPending at once instead of waiting, and a batch
// whose ack never comes counts as failed after AckTimeout.
func TestBackpressureNeverBlocks(t *testing.T) {
	srv := natstest.RunServer(t)
	direct, err := nats.Connect(srv.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(direct.Close)
	js, _ := jetstream.New(direct)
	if err := Ensure(context.Background(), js, StreamOpts{}, ConsumerOpts{}); err != nil {
		t.Fatal(err)
	}
	// Publishing goes through a proxy the test can freeze.
	proxy := natstest.NewProxy(t, srv.Addr().String())
	nc, err := nats.Connect(proxy.URL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	p := newPublisher(t, nc, Config{MaxPending: 2, AckTimeout: 300 * time.Millisecond})

	proxy.FreezeToServer()
	for i := range 2 {
		if err := p.Publish(batch("192.0.2.1", 1)); err != nil {
			t.Fatalf("publish %d of 2: %v", i, err)
		}
	}
	start := time.Now()
	err = p.Publish(batch("192.0.2.1", 1))
	if !errors.Is(err, ErrBackpressure) {
		t.Fatalf("third publish = %v, want ErrBackpressure", err)
	}
	if d := time.Since(start); d > 50*time.Millisecond {
		t.Errorf("refusing took %v; Publish must not wait", d)
	}

	// Neither ack arrives: both time out and count as failed, and their
	// slots free up.
	flush(t, p)
	if s := p.Stats(); s.Failed != 2 || s.Backpressure != 1 || s.Acked != 0 {
		t.Errorf("stats = %+v", s)
	}
	proxy.ThawToServer()
	p.mu.Lock()
	n := len(p.inflight)
	p.mu.Unlock()
	if n != 0 {
		t.Errorf("%d batches still held after their timeout", n)
	}
}

// TestBackpressureByBytes: MaxPendingBytes refuses on its own, well below
// MaxPending, and an ack frees the bytes it held.
func TestBackpressureByBytes(t *testing.T) {
	srv := natstest.RunServer(t)
	direct, err := nats.Connect(srv.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(direct.Close)
	js, _ := jetstream.New(direct)
	if err := Ensure(context.Background(), js, StreamOpts{}, ConsumerOpts{}); err != nil {
		t.Fatal(err)
	}
	proxy := natstest.NewProxy(t, srv.Addr().String())
	nc, err := nats.Connect(proxy.URL())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	p := newPublisher(t, nc, Config{MaxPendingBytes: 1, AckTimeout: 5 * time.Second})

	proxy.FreezeToServer()
	if err := p.Publish(batch("192.0.2.1", 1)); err != nil {
		t.Fatalf("with nothing pending: %v", err)
	}
	if err := p.Publish(batch("192.0.2.1", 1)); !errors.Is(err, ErrBackpressure) {
		t.Fatalf("over MaxPendingBytes = %v, want ErrBackpressure", err)
	}
	proxy.ThawToServer()
	flush(t, p)
	if err := p.Publish(batch("192.0.2.1", 1)); err != nil {
		t.Errorf("after the ack: %v", err)
	}
	flush(t, p)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.bytes != 0 {
		t.Errorf("%d bytes still counted with nothing in flight", p.bytes)
	}
}

func TestPublishRejectsBadExporter(t *testing.T) {
	nc, _ := natstest.RunJSConn(t)
	p := newPublisher(t, nc, Config{})
	b := batch("192.0.2.1", 1)
	b.ExporterIp = netip.MustParseAddr("192.0.2.1").AsSlice() // 4 bytes
	if err := p.Publish(b); !errors.Is(err, ErrExporterIP) {
		t.Errorf("4-byte exporter_ip: %v, want ErrExporterIP", err)
	}
}

func TestNewPublisherRejectsBadCollectorID(t *testing.T) {
	nc, _ := natstest.RunJSConn(t)
	if _, err := NewPublisher(nc, Config{CollectorID: "a.b"}); !errors.Is(err, ErrCollectorID) {
		t.Errorf("NewPublisher(a.b) = %v", err)
	}
}

// BenchmarkMarshal is the marshalling Publish does: vtprotobuf into a
// pooled buffer. With protobuf-go's MarshalAppend into a reused buffer the
// same batch took about 4x as long; both allocate nothing.
func BenchmarkMarshal(b *testing.B) {
	batch := batch("192.0.2.1", 1000)
	buf := make([]byte, 0, 256<<10)
	b.ReportAllocs()
	for b.Loop() {
		n := batch.SizeVT()
		buf = buf[:n]
		if _, err := batch.MarshalToSizedBufferVT(buf); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*1000), "ns/flow")
}
