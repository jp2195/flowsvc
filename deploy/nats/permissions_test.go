// Package nats_test checks permissions.conf against a NATS server.
package nats_test

import (
	"context"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/jp2195/flowsvc/events"
	flowv1 "github.com/jp2195/flowsvc/proto/flow/v1"
	"github.com/jp2195/flowsvc/sink"
)

// TestPermissions: under permissions.conf each process can do what it does,
// and not what the file says it cannot. The users connect with a password
// here, and with a certificate in a deployment; what they may do is the same.
func TestPermissions(t *testing.T) {
	b, err := os.ReadFile("permissions.conf")
	if err != nil {
		t.Fatal(err)
	}
	conf := regexp.MustCompile(`user: "CN=([a-z-]+)"`).ReplaceAllString(string(b), `user: "$1", password: "pw"`)
	if n := strings.Count(conf, `password: "pw"`); n != 4 {
		t.Fatalf("permissions.conf has %d users, want 4", n)
	}
	path := filepath.Join(t.TempDir(), "nats.conf")
	conf += "\nlisten: \"127.0.0.1:-1\"\njetstream { store_dir: \"" + t.TempDir() + "\" }\n"
	if err := os.WriteFile(path, []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	o, err := server.ProcessConfigFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s, err := server.NewServer(o)
	if err != nil {
		t.Fatal(err)
	}
	go s.Start()
	t.Cleanup(func() { s.Shutdown(); s.WaitForShutdown() })
	if !s.ReadyForConnections(10 * time.Second) {
		t.Fatal("nats-server not ready")
	}
	as := func(user string) (*nats.Conn, jetstream.JetStream) {
		t.Helper()
		nc, err := nats.Connect(s.ClientURL(), nats.UserInfo(user, "pw"), nats.ErrorHandler(func(*nats.Conn, *nats.Subscription, error) {}))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(nc.Close)
		js, err := jetstream.New(nc)
		if err != nil {
			t.Fatal(err)
		}
		return nc, js
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()

	// flowctl creates the streams, and updates them on a second run.
	_, flowctl := as("flowctl")
	for range 2 {
		if err := sink.Ensure(ctx, flowctl, sink.StreamOpts{}, sink.ConsumerOpts{}); err != nil {
			t.Fatal(err)
		}
		if err := events.Ensure(ctx, flowctl, events.StreamOpts{}); err != nil {
			t.Fatal(err)
		}
	}

	nc, collector := as("flow-collector")
	pub, err := sink.NewPublisher(nc, sink.Config{CollectorID: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	exporter := netip.MustParseAddr("192.0.2.1")
	ip := exporter.As16()
	if err := pub.Publish(&flowv1.FlowBatch{CollectorId: "c1", ExporterIp: ip[:], Records: []*flowv1.FlowRecord{{}}}); err != nil {
		t.Fatal(err)
	}
	if err := pub.Flush(ctx); err != nil || pub.Stats().Failed != 0 {
		t.Fatalf("the collector's publish: %v, %+v", err, pub.Stats())
	}

	// flow-events, with a flow not written yet and then with none.
	_, ejs := as("flow-events")
	if _, err := ejs.Stream(ctx, events.StreamName); err != nil {
		t.Errorf("flow-events reading its stream: %v", err)
	}
	stored := events.StoredFromConsumer(ejs)
	if until, err := stored(ctx); err != nil || time.Since(until) > time.Minute {
		t.Errorf("flow-events asking what is stored: %s, %v", until, err)
	}

	_, wjs := as("flow-writer")
	cons, err := wjs.Consumer(ctx, sink.StreamName, sink.WriterConsumer)
	if err != nil {
		t.Fatalf("flow-writer's consumer: %v", err)
	}
	m, err := cons.Next(jetstream.FetchMaxWait(5 * time.Second))
	if err != nil {
		t.Fatalf("flow-writer's fetch: %v", err)
	}
	if err := m.InProgress(); err != nil {
		t.Errorf("flow-writer's in-progress: %v", err)
	}
	if err := m.DoubleAck(ctx); err != nil {
		t.Errorf("flow-writer's ack: %v", err)
	}

	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	ev := events.Event{SpecVersion: "1.0", ID: "x", Source: "/flowsvc", Type: events.Types[0].CEType(), Subject: "192.0.2.1", Time: at}
	if _, err := events.NewPublisher(ejs).Publish(ctx, ev); err != nil {
		t.Errorf("flow-events' publish: %v", err)
	}
	var cfg events.Config
	if err := cfg.Defaults(); err != nil {
		t.Fatal(err)
	}
	if err := events.NewRunner(cfg, nil, stored, nil, slog.New(slog.DiscardHandler), events.Hooks{}).Recover(ctx, ejs); err != nil {
		t.Errorf("flow-events reading its events back: %v", err)
	}

	// What none of them may do. A refused request is never answered, so each
	// gets a short time.
	refused := func(what string, f func(ctx context.Context) error) {
		t.Helper()
		ctx, cancel := context.WithTimeout(ctx, 300*time.Millisecond)
		defer cancel()
		if err := f(ctx); err == nil {
			t.Errorf("%s was allowed", what)
		}
	}
	for name, js := range map[string]jetstream.JetStream{"flow-collector": collector, "flow-writer": wjs, "flow-events": ejs} {
		refused(name+" deleting FLOWS", func(ctx context.Context) error { return js.DeleteStream(ctx, sink.StreamName) })
		refused(name+" changing FLOWS", func(ctx context.Context) error {
			_, err := js.UpdateStream(ctx, sink.StreamConfig(sink.StreamOpts{MaxAge: time.Hour}))
			return err
		})
		refused(name+" adding a consumer to FLOWS", func(ctx context.Context) error {
			_, err := js.CreateConsumer(ctx, sink.StreamName, jetstream.ConsumerConfig{})
			return err
		})
	}
	refused("flow-collector reading flows", func(ctx context.Context) error {
		_, err := collector.Consumer(ctx, sink.StreamName, sink.WriterConsumer)
		return err
	})
	for name, js := range map[string]jetstream.JetStream{"flow-writer": wjs, "flow-events": ejs} {
		refused(name+" publishing flows", func(ctx context.Context) error {
			_, err := js.Publish(ctx, sink.Subject("c1", exporter), nil)
			return err
		})
	}
}
