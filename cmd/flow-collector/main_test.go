package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jp2195/netkit/natsutil/natstest"
	"github.com/jp2195/netkit/secret"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/jp2195/flowsvc/internal/flowgen"
	flowv1 "github.com/jp2195/flowsvc/proto/flow/v1"
	"github.com/jp2195/flowsvc/sink"
)

// Addresses come from the documentation ranges (RFC 5737).

func writeFile(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadConfig(t *testing.T) {
	cfg, err := LoadConfig(writeFile(t, "collector_id: edge-1\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Listeners) != 3 || cfg.Listeners[0].Addr != ":2055" || cfg.Listeners[2].Addr != ":6343" ||
		cfg.Listeners[0].Sockets != runtime.NumCPU() || cfg.MetricsListen != "0.0.0.0:9480" ||
		cfg.BatchRecords != 1000 || cfg.BatchMaxAge != 200*time.Millisecond || cfg.RecvBuffer != 32<<20 ||
		cfg.TemplateExpiry != 6*time.Hour || cfg.SamplingExpiry != 6*time.Hour {
		t.Errorf("defaults = %+v", cfg)
	}
	cfg, err = LoadConfig(writeFile(t, `collector_id: edge-1
exporters: [192.0.2.0/24, "2001:db8::/32"]
sampling_rates: {192.0.2.9: 512}
listeners: [{addr: "127.0.0.1:2055", sockets: 2}]
`))
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Exporters) != 2 || cfg.Exporters[1].String() != "2001:db8::/32" ||
		cfg.SamplingRates[netip.MustParseAddr("192.0.2.9")] != 512 || cfg.Listeners[0].Sockets != 2 {
		t.Errorf("from file = %+v", cfg)
	}
	for name, body := range map[string]string{
		"misspelt key":          "collector_id: a\nexporter: [192.0.2.0/24]\n",
		"bad collector id":      "collector_id: a.b\n",
		"zero sampling rate":    "collector_id: a\nsampling_rates: {192.0.2.9: 0}\n",
		"prefix that is not":    "collector_id: a\nexporters: [192.0.2.0/33]\n",
		"negative batch":        "collector_id: a\nbatch_records: -1\n",
		"listener without addr": "collector_id: a\nlisteners: [{sockets: 1}]\n",
	} {
		if _, err := LoadConfig(writeFile(t, body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

type live struct {
	js       jetstream.JetStream
	cfg      Config
	cancel   context.CancelFunc
	done     chan error
	ready    ready
	stopOnce sync.Once
}

// startLive runs the collector against an embedded JetStream with FLOWS.
func startLive(t *testing.T, mod func(*Config)) *live {
	t.Helper()
	nc, js := natstest.RunJSConn(t)
	if err := sink.Ensure(context.Background(), js, sink.StreamOpts{}, sink.ConsumerOpts{}); err != nil {
		t.Fatal(err)
	}
	cfg := Config{
		CollectorID: "edge-1", NatsURL: secret.NewNatsURL(nc.ConnectedUrl()),
		Listeners:  []Listener{{Addr: "127.0.0.1:0", Sockets: 2}},
		RecvBuffer: 4 << 20, BatchRecords: 1000, BatchMaxAge: 50 * time.Millisecond, MaxPending: 256,
		TemplateExpiry: time.Hour, SamplingExpiry: time.Hour, MetricsListen: "127.0.0.1:0",
	}
	if mod != nil {
		mod(&cfg)
	}
	ctx, cancel := context.WithCancel(context.Background())
	l := &live{js: js, cfg: cfg, cancel: cancel, done: make(chan error, 1)}
	rc := make(chan ready, 1)
	go func() { l.done <- run(ctx, cfg, func(r ready) { rc <- r }) }()
	select {
	case l.ready = <-rc:
	case err := <-l.done:
		t.Fatalf("run returned before it was ready: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("run never became ready")
	}
	t.Cleanup(func() { l.stop(t) })
	return l
}

// stop cancels run and waits for it; a second call does nothing.
func (l *live) stop(t *testing.T) {
	l.stopOnce.Do(func() {
		l.cancel()
		select {
		case err := <-l.done:
			if err != nil && !errors.Is(err, context.Canceled) {
				t.Errorf("run: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Error("run did not return after cancel")
		}
	})
}

func flows(n int) []flowgen.Flow {
	now := time.Now()
	fs := make([]flowgen.Flow, n)
	for i := range fs {
		fs[i] = flowgen.Flow{
			Src: netip.MustParseAddr("198.51.100.7"), Dst: netip.MustParseAddr("203.0.113.9"),
			SrcPort: uint16(1024 + i), DstPort: 443, Proto: 6, Bytes: 1500, Packets: 1,
			Start: now.Add(-time.Second), End: now,
		}
	}
	return fs
}

// sendFlows sends an exporter's templates, then n flows, to the collector.
func (l *live) sendFlows(t *testing.T, e *flowgen.Exporter, n int) {
	t.Helper()
	// From one port, as an exporter does: the kernel then hands them all to one
	// socket, which reads them in order.
	l.send(t, append([][]byte{e.Templates(time.Now())}, e.Data(time.Now(), flows(n), 25)...)...)
}

func (l *live) send(t *testing.T, datagrams ...[]byte) {
	t.Helper()
	c, err := net.DialUDP("udp4", nil, net.UDPAddrFromAddrPort(l.ready.Listeners[0]))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, dg := range datagrams {
		if _, err := c.Write(dg); err != nil {
			t.Fatal(err)
		}
	}
}

// records reads every batch on FLOWS so far.
func (l *live) records(t *testing.T) []*flowv1.FlowRecord {
	t.Helper()
	ctx := context.Background()
	s, err := l.js.Stream(ctx, sink.StreamName)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := s.Info(ctx)
	var out []*flowv1.FlowRecord
	for seq := uint64(1); seq <= info.State.LastSeq; seq++ {
		m, err := s.GetMsg(ctx, seq)
		if err != nil {
			continue
		}
		var b flowv1.FlowBatch
		if err := b.UnmarshalVT(m.Data); err != nil {
			t.Fatalf("batch %d: %v", seq, err)
		}
		if b.CollectorId != l.cfg.CollectorID {
			t.Fatalf("batch %d from collector %q", seq, b.CollectorId)
		}
		out = append(out, b.Records...)
	}
	return out
}

func (l *live) waitRecords(t *testing.T, n int) []*flowv1.FlowRecord {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		rs := l.records(t)
		if len(rs) >= n || time.Now().After(deadline) {
			return rs
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// TestRun: flows sent over UDP come out on FLOWS, scaled by the announced
// rate, and /status, /metrics and /readyz report them.
func TestRun(t *testing.T) {
	l := startLive(t, func(c *Config) { c.Exporters = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")} })
	l.sendFlows(t, &flowgen.Exporter{Protocol: flowgen.IPFIX, Domain: 3, SamplingInterval: 50}, 2500)
	rs := l.waitRecords(t, 2500)
	if len(rs) != 2500 {
		t.Fatalf("%d records on FLOWS, want 2500", len(rs))
	}
	for _, r := range rs {
		if r.Bytes != 1500*50 || r.SamplingRate != 50 {
			t.Fatalf("record %v: want 1500 bytes scaled 1 in 50", r)
		}
	}
	// A datagram nothing can decode.
	c, _ := net.DialUDP("udp4", nil, net.UDPAddrFromAddrPort(l.ready.Listeners[0]))
	_, _ = c.Write([]byte{0, 7, 0, 0})
	c.Close()
	time.Sleep(100 * time.Millisecond)

	base := "http://" + l.ready.Metrics
	if code, _ := get(t, base+"/readyz"); code != 200 {
		t.Errorf("/readyz = %d", code)
	}
	_, body := get(t, base+"/status")
	var st statusReport
	if err := json.Unmarshal([]byte(body), &st); err != nil {
		t.Fatalf("/status: %v\n%s", err, body)
	}
	if st.CollectorID != "edge-1" || len(st.Listeners) != 1 || st.Listeners[0].Sockets != 2 ||
		st.Stats.Flows != 2500 || len(st.Exporters) != 1 || st.Exporters[0].Addr.String() != "127.0.0.1" ||
		st.Exporters[0].Flows != 2500 || st.Exporters[0].Templates != 3 || st.Exporters[0].SamplingRate != 50 ||
		st.Exporters[0].DecodeErrors != 1 || st.Exporters[0].Protocol != "ipfix" ||
		!strings.Contains(body, `"templates_missing":0,"templates":3,"sampling_rate":50,"last_template_miss":null`) {
		t.Errorf("/status = %s", body)
	}
	_, metrics := get(t, base+"/metrics")
	for _, want := range []string{
		"flowsvc_collector_flows_total 2500",
		`flowsvc_collector_exporter_flows_total{exporter="127.0.0.1"} 2500`,
		`flowsvc_collector_exporter_sampling_rate{exporter="127.0.0.1"} 50`,
		`flowsvc_collector_decode_errors_total{protocol="unknown"} 1`,
		`flowsvc_collector_dropped_datagrams_total{reason="decode_error"} 1`,
		"flowsvc_collector_templates 3",
		"flowsvc_collector_batch_records_count",
		"flowsvc_collector_publish_ack_seconds_count",
		`flowsvc_build_info{component="collector"`,
	} {
		if !strings.Contains(metrics, want) {
			t.Errorf("/metrics lacks %q", want)
		}
	}
}

// TestRunAllowlistDrops: with an allowlist that excludes the sender,
// nothing is decoded or published.
func TestRunAllowlistDrops(t *testing.T) {
	l := startLive(t, func(c *Config) { c.Exporters = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")} })
	l.sendFlows(t, &flowgen.Exporter{Protocol: flowgen.IPFIX}, 100)
	time.Sleep(300 * time.Millisecond)
	if rs := l.records(t); len(rs) != 0 {
		t.Errorf("%d records from a source outside the allowlist", len(rs))
	}
	_, metrics := get(t, "http://"+l.ready.Metrics+"/metrics")
	if !strings.Contains(metrics, `flowsvc_collector_dropped_datagrams_total{reason="not_allowed"} 5`) ||
		!strings.Contains(metrics, "flowsvc_collector_templates 0") {
		t.Errorf("allowlist drops not counted, or templates stored:\n%s", grep(metrics, "not_allowed|templates "))
	}
}

// TestRunSamplingOverride: a configured rate replaces the exported one.
func TestRunSamplingOverride(t *testing.T) {
	l := startLive(t, func(c *Config) {
		c.SamplingRates = map[netip.Addr]uint32{netip.MustParseAddr("127.0.0.1"): 7}
	})
	l.sendFlows(t, &flowgen.Exporter{Protocol: flowgen.NetFlowV9, SamplingInterval: 50}, 10)
	rs := l.waitRecords(t, 10)
	if len(rs) != 10 || rs[0].SamplingRate != 7 || rs[0].Bytes != 1500*7 {
		t.Errorf("%d records, first %v; want rate 7 from the config", len(rs), rs)
	}
}

// TestShutdownFlushes: batches still open when the collector stops are
// published on the way out.
func TestShutdownFlushes(t *testing.T) {
	l := startLive(t, func(c *Config) { c.BatchMaxAge = time.Hour })
	l.sendFlows(t, &flowgen.Exporter{Protocol: flowgen.IPFIX}, 30)
	time.Sleep(200 * time.Millisecond)
	if rs := l.records(t); len(rs) != 0 {
		t.Fatalf("%d records published before the batch was full or old", len(rs))
	}
	l.stop(t)
	if rs := l.records(t); len(rs) != 30 {
		t.Errorf("%d records after shutdown, want the 30 held", len(rs))
	}
}

// TestStateSurvivesRestart: a restarted collector decodes an exporter that
// has not resent its templates, at the rate it announced before.
func TestStateSurvivesRestart(t *testing.T) {
	file := filepath.Join(t.TempDir(), "state.json")
	exp := &flowgen.Exporter{Protocol: flowgen.IPFIX, SamplingInterval: 50}
	first := startLive(t, func(c *Config) { c.StateFile = file })
	first.sendFlows(t, exp, 10)
	if n := len(first.waitRecords(t, 10)); n != 10 {
		t.Fatalf("%d records before the restart, want 10", n)
	}
	first.stop(t)

	second := startLive(t, func(c *Config) { c.StateFile = file })
	second.send(t, exp.Data(time.Now(), flows(10), 25)...)
	rs := second.waitRecords(t, 10)
	if len(rs) != 10 || rs[0].SamplingRate != 50 {
		t.Fatalf("%d records after the restart, first %v; want 10 at 1 in 50", len(rs), rs)
	}
	second.stop(t)

	// A damaged file costs the wait for templates, not the collector.
	if err := os.WriteFile(file, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	startLive(t, func(c *Config) { c.StateFile = file })
}

func grep(s, pattern string) string {
	var out []string
	for line := range strings.Lines(s) {
		for _, p := range strings.Split(pattern, "|") {
			if strings.Contains(line, p) && !strings.HasPrefix(line, "#") {
				out = append(out, strings.TrimSpace(line))
			}
		}
	}
	return strings.Join(out, "\n")
}
