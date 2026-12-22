package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/jp2195/netkit/natsutil/natstest"
	"github.com/jp2195/netkit/secret"

	"github.com/jp2195/flowsvc/chtest"
	"github.com/jp2195/flowsvc/deploy/clickhouse"
	"github.com/jp2195/flowsvc/events"
	"github.com/jp2195/flowsvc/sink"
)

func writeFile(t *testing.T, name, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoadConfig(t *testing.T) {
	cfg, err := LoadConfig("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.MetricsListen != "0.0.0.0:9484" || cfg.NatsURL.RevealSecret() != "nats://127.0.0.1:4222" ||
		cfg.Events.Source != "/flowsvc" || cfg.Events.ExporterSilent.After != 10*time.Minute || cfg.Events.TopTalkers.Limit != 10 {
		t.Errorf("defaults = %+v", cfg)
	}
	cfg, err = LoadConfig(writeFile(t, "e.yaml", "source: /flowsvc/eu-1\n"+
		"exporter_silence: {after: 5m}\ntop_talkers: {window: 30m, settle: 3m, limit: 5}\n"+
		"site_traffic: {baseline: 24h, min_change: 0.25, min_bps: 1e9}\n"))
	e := cfg.Events
	if err != nil || e.Source != "/flowsvc/eu-1" || e.ExporterSilent.After != 5*time.Minute || e.TopTalkers.Window != 30*time.Minute ||
		e.TopTalkers.Settle != 3*time.Minute || e.TopTalkers.Limit != 5 || e.SiteTraffic.Baseline != 24*time.Hour ||
		e.SiteTraffic.MinChange != 0.25 || e.SiteTraffic.MinBPS != 1e9 || e.SiteTraffic.Window != 15*time.Minute {
		t.Errorf("from file: %+v, %v", e, err)
	}
	for name, body := range map[string]string{
		"misspelt key":   "top_talker: {limit: 5}\n",
		"misspelt inner": "top_talkers: {limt: 5}\n",
		"bad window":     "top_talkers: {window: 7s}\n",
		"bad log level":  "log_level: loud\n",
		"half a keypair": "nats_tls:\n  cert_file: /x.pem\n",
	} {
		if _, err := LoadConfig(writeFile(t, "e.yaml", body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestRunNeedsTheStream(t *testing.T) {
	nc, _ := natstest.RunJSConn(t)
	cfg, _ := LoadConfig("")
	cfg.NatsURL = secret.NewNatsURL(nc.ConnectedUrl())
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := run(ctx, cfg, nil); err == nil || !strings.Contains(err.Error(), "flowctl streams apply") {
		t.Errorf("err = %v", err)
	}
}

// TestRun runs flow-events against a live ClickHouse holding an exporter
// silent for half an hour and a top AS that changed between the last two
// windows: both events reach FLOW_EVENTS, every detector's queries are ones
// ClickHouse accepts, and the metrics say so.
func TestRun(t *testing.T) {
	c, db := chtest.Require(t)
	for _, s := range append(clickhouse.Schema(db), clickhouse.Roles(db)...) {
		chtest.Exec(t, c, s)
	}
	nc, js := natstest.RunJSConn(t)
	ctx := context.Background()
	if err := events.Ensure(ctx, js, events.StreamOpts{}); err != nil {
		t.Fatal(err)
	}
	if err := sink.Ensure(ctx, js, sink.StreamOpts{}, sink.ConsumerOpts{}); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadConfig("")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	end := cfg.Events.TopTalkers.WindowConfig
	due := func(at time.Time) time.Time { return at.Add(-end.Settle).Truncate(end.Window) }
	cur := due(now).Add(-end.Window)
	prev := cur.Add(-end.Window)

	row := func(at time.Time, exporter string, srcAS int, bytes int) string {
		return fmt.Sprintf("(toDateTime64('%s', 9, 'UTC'), toIPv6('%s'), 'ipfix', %d, 10, toIPv6('198.51.100.1'), toIPv6('203.0.113.1'), 40000, 443, 6, 1, 2, %d, 64511)",
			at.Format("2006-01-02 15:04:05.000000000"), exporter, bytes, srcAS)
	}
	rows := []string{
		// 192.0.2.1 last sent half an hour ago; 192.0.2.2 sends now. AS0
		// is never ranked.
		row(now.Add(-30*time.Minute), "192.0.2.1", 0, 100),
		row(now.Add(-20*time.Second), "192.0.2.2", 0, 100),
		// The previous window: 64496 then 64502. The current one: 64496
		// then 64500. So 64500 entered and 64502 left.
		row(prev.Add(time.Minute), "192.0.2.2", 64496, 9_000_000),
		row(prev.Add(2*time.Minute), "192.0.2.2", 64502, 5_000_000),
		row(cur.Add(time.Minute), "192.0.2.2", 64496, 9_000_000),
		row(cur.Add(2*time.Minute), "192.0.2.2", 64500, 5_000_000),
	}
	chtest.Exec(t, c, "INSERT INTO "+db+".ingest (ts, exporter_ip, flow_type, bytes, packets, src_addr, dst_addr, src_port, dst_port, proto, in_if, out_if, src_as, dst_as) VALUES "+strings.Join(rows, ", "))

	o := chtest.Options()
	cfg.NatsURL = secret.NewNatsURL(nc.ConnectedUrl())
	cfg.ClickHouseDSN = secret.NewClickHouseDSN("clickhouse://" + o.User + ":" + o.Password + "@" + o.Address + "/" + db)
	cfg.MetricsListen = "127.0.0.1:0"
	rctx, cancel := context.WithCancel(ctx)
	addr := make(chan string, 1)
	done := make(chan error, 1)
	go func() { done <- run(rctx, cfg, func(a string) { addr <- a }) }()
	defer func() {
		cancel()
		if err := <-done; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("run: %v", err)
		}
	}()
	var metricsAddr string
	select {
	case metricsAddr = <-addr:
	case err := <-done:
		t.Fatalf("run: %v", err)
	}

	got := map[string]map[string]any{}
	deadline := time.Now().Add(20 * time.Second)
	for len(got) < 2 && time.Now().Before(deadline) {
		if !due(time.Now().UTC()).Equal(due(now)) {
			t.Skip("a window ended while the test ran; the next run judges the one it set up")
		}
		got = readEvents(t, js)
		time.Sleep(100 * time.Millisecond)
	}
	silent, ok := got["flow.v1.exporter_silent 192.0.2.1"]
	if !ok {
		t.Fatalf("no silent event: %v", keys(got))
	}
	if d := silent["data"].(map[string]any); d["exporter"] != "192.0.2.1" || d["silent_after_seconds"] != float64(600) {
		t.Errorf("silent data %v", d)
	}
	shift, ok := got["flow.v1.top_talker_shift src_as"]
	if !ok {
		t.Fatalf("no top talker shift: %v", keys(got))
	}
	d := shift["data"].(map[string]any)
	// 5,000,000 bytes over 15 minutes: 44,444 b/s, second each time.
	talker := func(v any) string {
		l, _ := v.([]any)
		if len(l) != 1 {
			return fmt.Sprint(v)
		}
		x := l[0].(map[string]any)
		return fmt.Sprintf("AS%v #%v %.0f", x["as"], x["rank"], x["bps"])
	}
	if talker(d["entered"]) != "AS64500 #2 44444" || talker(d["left"]) != "AS64502 #2 44444" {
		t.Errorf("shift entered %v left %v", d["entered"], d["left"])
	}
	if len(got) != 2 {
		t.Errorf("events: %v", keys(got))
	}

	// Every detector's check ran, and none failed: the site traffic query
	// too, though with no sites it finds nothing.
	resp, err := http.Get("http://" + metricsAddr + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	m := string(body)
	for _, want := range []string{
		`flowsvc_events_published_total{type="exporter_silent"} 1`,
		`flowsvc_events_published_total{type="top_talker_shift"} 1`,
		`flowsvc_events_check_errors_total{detector="exporter_silence"} 0`,
		`flowsvc_events_check_errors_total{detector="top_talkers"} 0`,
		`flowsvc_events_check_errors_total{detector="site_traffic"} 0`,
		`flowsvc_events_last_check_success_timestamp_seconds{detector="site_traffic"}`,
		"flowsvc_events_flows_stored_until_timestamp_seconds 1",
	} {
		if !strings.Contains(m, want) {
			t.Errorf("metrics lack %s", want)
		}
	}
}

// readEvents is every event on FLOW_EVENTS, by type and subject.
func readEvents(t *testing.T, js jetstream.JetStream) map[string]map[string]any {
	t.Helper()
	ctx := context.Background()
	s, err := js.Stream(ctx, events.StreamName)
	if err != nil {
		t.Fatal(err)
	}
	info, err := s.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]map[string]any{}
	for seq := info.State.FirstSeq; seq > 0 && seq <= info.State.LastSeq; seq++ {
		m, err := s.GetMsg(ctx, seq)
		if err != nil {
			continue
		}
		var e map[string]any
		if err := json.Unmarshal(m.Data, &e); err != nil {
			t.Fatalf("%s: %v", m.Data, err)
		}
		if m.Header.Get(nats.MsgIdHdr) != e["id"] {
			t.Errorf("message id %q, event id %v", m.Header.Get(nats.MsgIdHdr), e["id"])
		}
		out[fmt.Sprint(e["type"], " ", e["subject"])] = e
	}
	return out
}

func keys(m map[string]map[string]any) []string {
	out := []string{}
	for k := range m {
		out = append(out, k)
	}
	return out
}
