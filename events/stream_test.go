package events

import (
	"context"
	"encoding/json"
	"net/netip"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/jp2195/flowsvc/query"
	"github.com/jp2195/netkit/natsutil/natstest"
)

func TestStreamConfig(t *testing.T) {
	c := StreamConfig(StreamOpts{})
	if c.Name != "FLOW_EVENTS" || len(c.Subjects) != 1 || c.Subjects[0] != "events.flow.v1.*" ||
		c.MaxAge != 7*24*time.Hour || c.Replicas != 1 || c.Duplicates != DuplicateWindow || c.Storage != jetstream.FileStorage {
		t.Errorf("%+v", c)
	}
	if c := StreamConfig(StreamOpts{MaxAge: time.Hour, Replicas: 3}); c.MaxAge != time.Hour || c.Replicas != 3 {
		t.Errorf("opts ignored: %+v", c)
	}
}

// TestPublishAndRecover: events reach FLOW_EVENTS on their type's subject as
// structured CloudEvents, an id is stored once, and a new runner rebuilds
// which exporters are silent from what was published.
func TestPublishAndRecover(t *testing.T) {
	nc, js := natstest.RunJSConn(t)
	ctx := context.Background()
	if err := Ensure(ctx, js, StreamOpts{}); err != nil {
		t.Fatal(err)
	}
	// Twice: idempotent.
	if err := Ensure(ctx, js, StreamOpts{}); err != nil {
		t.Fatal(err)
	}
	sub, err := nc.SubscribeSync(SubjectPrefix + ".>")
	if err != nil {
		t.Fatal(err)
	}

	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	a, b := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("192.0.2.2")
	src := &fakeSource{exporters: []query.ExporterTraffic{{IP: a, LastSeen: now.Add(-time.Hour)}, {IP: b, LastSeen: now.Add(-time.Hour)}}}
	pub := NewPublisher(js)
	r := newTestRunner(t, defaults(t), src, pub, &now)
	r.Tick(ctx)

	m, err := sub.NextMsg(2 * time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if m.Subject != "events.flow.v1.exporter_silent" || m.Header.Get("Content-Type") != ContentType || m.Header.Get(nats.MsgIdHdr) == "" {
		t.Errorf("message %s %v", m.Subject, m.Header)
	}
	var e map[string]any
	if err := json.Unmarshal(m.Data, &e); err != nil || e["specversion"] != "1.0" || e["type"] != "flow.v1.exporter_silent" || e["id"] != m.Header.Get(nats.MsgIdHdr) {
		t.Errorf("body %s: %v", m.Data, err)
	}

	// The same event again, as a second replica would publish it: stored
	// once.
	first := r.silence.silent
	r2 := newTestRunner(t, defaults(t), src, pub, &now)
	r2.Tick(ctx)
	s, err := js.Stream(ctx, StreamName)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := s.Info(ctx)
	if info.State.Msgs != 2 || len(first) != 2 {
		t.Fatalf("stored %d events, %d silent", info.State.Msgs, len(first))
	}

	// b resumes; then a runner that starts afresh knows only a is silent.
	src.exporters[1] = query.ExporterTraffic{IP: b, LastSeen: now.Add(time.Minute), Recent: true}
	now = now.Add(2 * time.Minute)
	r.Tick(ctx)
	r3 := newTestRunner(t, defaults(t), src, pub, &now)
	if err := r3.Recover(ctx, js); err != nil {
		t.Fatal(err)
	}
	if len(r3.silence.silent) != 1 || !r3.silence.silent[a].Equal(now.Add(-2*time.Minute-time.Hour).Truncate(time.Minute)) {
		t.Fatalf("recovered %v", r3.silence.silent)
	}
	// So it says nothing new.
	r3.Tick(ctx)
	info, _ = s.Info(ctx)
	if info.State.Msgs != 3 {
		t.Errorf("after recovery: %d events stored", info.State.Msgs)
	}

	// An empty stream recovers to nothing.
	if err := js.DeleteStream(ctx, StreamName); err != nil {
		t.Fatal(err)
	}
	if err := Ensure(ctx, js, StreamOpts{}); err != nil {
		t.Fatal(err)
	}
	r4 := newTestRunner(t, defaults(t), src, pub, &now)
	if err := r4.Recover(ctx, js); err != nil || len(r4.silence.silent) != 0 {
		t.Errorf("empty stream: %v %v", r4.silence.silent, err)
	}
}

func TestPublishRefusesForeignTypes(t *testing.T) {
	_, js := natstest.RunJSConn(t)
	if _, err := NewPublisher(js).Publish(context.Background(), Event{Type: "com.example.other"}); err == nil {
		t.Error("published an unknown type")
	}
}
