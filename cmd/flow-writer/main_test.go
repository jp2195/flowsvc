package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jp2195/netkit/natsutil/natstest"
	"github.com/jp2195/netkit/secret"

	"github.com/jp2195/flowsvc/chtest"
	"github.com/jp2195/flowsvc/deploy/clickhouse"
	flowv1 "github.com/jp2195/flowsvc/proto/flow/v1"
	"github.com/jp2195/flowsvc/sink"
	"github.com/jp2195/flowsvc/writer"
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
	if cfg.MetricsListen != "0.0.0.0:9481" || cfg.BatchRows != 50_000 || cfg.BatchWait != time.Second ||
		cfg.FetchSize != 100 || cfg.NatsURL.RevealSecret() != "nats://127.0.0.1:4222" {
		t.Errorf("defaults = %+v", cfg)
	}
	cfg, err = LoadConfig(writeFile(t, "w.yaml", "batch_rows: 1000\nbatch_wait: 250ms\nlog_format: json\n"))
	if err != nil || cfg.BatchRows != 1000 || cfg.BatchWait != 250*time.Millisecond || cfg.LogFormat != "json" {
		t.Errorf("from file: %+v, %v", cfg, err)
	}
	for name, body := range map[string]string{
		"misspelt key":   "batch_row: 10\n",
		"negative rows":  "batch_rows: -1\n",
		"bad log level":  "log_level: loud\n",
		"half a keypair": "nats_tls:\n  cert_file: /x.pem\n",
	} {
		if _, err := LoadConfig(writeFile(t, "w.yaml", body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestClickHouseDSN(t *testing.T) {
	cfg := Config{ClickHouseDSN: secret.NewClickHouseDSN("clickhouse://fw:s3cr3t@ch.internal/flows")}
	o, db, err := cfg.clickHouse()
	if err != nil || db != "flows" || o.Address != "ch.internal:9000" || o.User != "fw" || o.Password != "s3cr3t" || o.Database != "flows" {
		t.Errorf("parsed %+v, %q, %v", o, db, err)
	}
	cfg.ClickHousePasswordFile = writeFile(t, "pw", "fromfile\n")
	if o, _, _ := cfg.clickHouse(); o.Password != "fromfile" {
		t.Errorf("password file: %q, want fromfile", o.Password)
	}
	for _, dsn := range []string{
		"clickhouse://fw:s3cr3t@ch.internal:9000",          // no database
		"clickhouse://fw:s3cr3t@ch.internal:9000/fl-ows",   // not an identifier
		"http://fw:s3cr3t@ch.internal:9000/flows",          // wrong scheme
		"clickhouse://fw:s3cr3t@ch.internal:9000/flows%zz", // does not parse
	} {
		_, _, err := Config{ClickHouseDSN: secret.NewClickHouseDSN(dsn)}.clickHouse()
		if err == nil {
			t.Errorf("%s: accepted", dsn)
		} else if strings.Contains(err.Error(), "s3cr3t") {
			t.Errorf("%s: the error shows the password: %v", dsn, err)
		}
	}
}

func a16(s string) []byte {
	a := netip.MustParseAddr(s).As16()
	return a[:]
}

type live struct {
	cfg Config
	pub *sink.Publisher
	db  string
}

// setupLive provisions FLOWS and a database for the writer to run against.
func setupLive(t *testing.T, applySchema bool) *live {
	t.Helper()
	c, db := chtest.Require(t)
	if applySchema {
		for _, s := range append(clickhouse.Schema(db), clickhouse.Roles(db)...) {
			chtest.Exec(t, c, s)
		}
	}
	nc, js := natstest.RunJSConn(t)
	if err := sink.Ensure(context.Background(), js, sink.StreamOpts{}, sink.ConsumerOpts{}); err != nil {
		t.Fatal(err)
	}
	pub, err := sink.NewPublisher(nc, sink.Config{CollectorID: "edge-1"})
	if err != nil {
		t.Fatal(err)
	}
	o := chtest.Options()
	return &live{
		pub: pub, db: db,
		cfg: Config{
			NatsURL:       secret.NewNatsURL(nc.ConnectedUrl()),
			ClickHouseDSN: secret.NewClickHouseDSN("clickhouse://" + o.User + ":" + o.Password + "@" + o.Address + "/" + db),
			MetricsListen: "127.0.0.1:0",
			BatchRows:     50_000, BatchWait: 100 * time.Millisecond, FetchSize: 100,
		},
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

// TestRun runs flow-writer against live NATS and ClickHouse: published
// batches land in flows.raw, /readyz is ready, and /metrics counts them.
func TestRun(t *testing.T) {
	l := setupLive(t, true)
	ctx, cancel := context.WithCancel(context.Background())
	addr := make(chan string, 1)
	done := make(chan error, 1)
	go func() { done <- run(ctx, l.cfg, func(a string) { addr <- a }) }()
	var base string
	select {
	case a := <-addr:
		base = "http://" + a
	case err := <-done:
		t.Fatalf("run returned before listening: %v", err)
	case <-time.After(15 * time.Second):
		t.Fatal("run did not start listening")
	}

	b := &flowv1.FlowBatch{ExporterIp: a16("192.0.2.1")}
	for i := range 3 {
		b.Records = append(b.Records, &flowv1.FlowRecord{
			FlowType: flowv1.FlowType_FLOW_TYPE_IPFIX, TimeReceivedNs: uint64(time.Now().UnixNano()),
			Bytes: 100, Packets: 1, SrcPort: uint32(i),
		})
	}
	if err := l.pub.Publish(b); err != nil {
		t.Fatal(err)
	}

	c, _ := chtest.Require(t) // a second connection for the checks
	deadline := time.Now().Add(15 * time.Second)
	for {
		n, _ := strconv.Atoi(chtest.Strings(t, c, "SELECT toString(count()) FROM "+l.db+".raw")[0])
		if n == 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("raw has %d rows, want 3", n)
		}
		time.Sleep(50 * time.Millisecond)
	}
	if code, body := get(t, base+"/readyz"); code != 200 {
		t.Errorf("/readyz = %d %q", code, body)
	}
	// The rows can be read a moment before the insert returns and is counted.
	var metrics string
	for {
		_, metrics = get(t, base+"/metrics")
		if strings.Contains(metrics, "flowsvc_writer_rows_total 3") || time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, want := range []string{
		"flowsvc_writer_rows_total 3",
		"flowsvc_writer_batches_total 1",
		"flowsvc_writer_inserts_total 1",
		"flowsvc_writer_insert_duration_seconds_count 1",
		`flowsvc_build_info{component="writer"`,
	} {
		if !strings.Contains(metrics, want) {
			t.Errorf("/metrics lacks %q", want)
		}
	}

	cancel()
	select {
	case err := <-done:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("run after cancel: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Error("run did not return after cancel")
	}
}

func TestRunRefusesWrongSchema(t *testing.T) {
	l := setupLive(t, true)
	c, _ := chtest.Require(t)
	chtest.Exec(t, c, "INSERT INTO "+l.db+".schema_version (version) VALUES (99)")
	// A writer that failed to refuse would run until the deadline.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := run(ctx, l.cfg, nil)
	if !errors.Is(err, writer.ErrSchemaVersion) {
		t.Errorf("run = %v, want ErrSchemaVersion", err)
	}
}

func TestRunRefusesMissingConsumer(t *testing.T) {
	_, db := chtest.Require(t)
	url := natstest.RunServer(t).ClientURL() // JetStream, but no FLOWS
	o := chtest.Options()
	cfg := Config{
		NatsURL:       secret.NewNatsURL(url),
		ClickHouseDSN: secret.NewClickHouseDSN("clickhouse://" + o.User + ":" + o.Password + "@" + o.Address + "/" + db),
		MetricsListen: "127.0.0.1:0",
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	err := run(ctx, cfg, nil)
	if err == nil || !strings.Contains(err.Error(), "flowctl streams apply") {
		t.Errorf("run = %v, want an error pointing at flowctl streams apply", err)
	}
}
