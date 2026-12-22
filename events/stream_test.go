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
	"github.com/jp2195/flowsvc/sink"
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

// TestRecoverWindows: a restarted flow-events goes on from the last window
// it reported a change in, publishes the rest of that window's events and
// none twice, and believes neither another deployment's events nor ones from
// the future.
func TestRecoverWindows(t *testing.T) {
	_, js := natstest.RunJSConn(t)
	ctx := context.Background()
	if err := Ensure(ctx, js, StreamOpts{}); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 21, 12, 47, 10, 0, time.UTC)
	noon := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	dims := []string{"src_site", "dst_site"}
	src := &fakeSource{ranks: map[string][]query.Row{
		rankKey(dims, noon.Add(-7*24*time.Hour)): pairs("ams1", "fra1", 10e6, "ams1", "lon1", 10e6),
		rankKey(dims, noon):                      pairs("ams1", "fra1", 30e6, "ams1", "lon1", 30e6),
	}}
	pub := NewPublisher(js)
	end := noon.Add(15 * time.Minute)
	// Stopped between the window's two events; another deployment, later.
	for _, e := range []Event{
		newEvent("/flowsvc", SiteTrafficChange, "ams1->fra1", end, end.Format(time.RFC3339), SiteTrafficChangeData{}),
		newEvent("/flowsvc", TopTalkerShift, "src_as", end, end.Format(time.RFC3339), TopTalkerShiftData{}),
		newEvent("/flowsvc", TopTalkerShift, "src_as", now.Add(48*time.Hour), "x", TopTalkerShiftData{}),
		newEvent("/flowsvc", SiteTrafficChange, "ams1->fra1", now.Add(48*time.Hour), "x", SiteTrafficChangeData{}),
		newEvent("/other", TopTalkerShift, "src_as", end.Add(time.Hour), "x", TopTalkerShiftData{}),
		newEvent("/other", ExporterSilent, "192.0.2.1", end, "x", ExporterSilentData{Exporter: "192.0.2.1", LastSeen: noon}),
	} {
		if _, err := pub.Publish(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	rec := &fakePub{}
	r := newTestRunner(t, defaults(t), src, rec, &now)
	if err := r.Recover(ctx, js); err != nil {
		t.Fatal(err)
	}
	if !r.talkers.judged["src_as"].Equal(end) || !r.talkers.judged["dst_as"].IsZero() || len(r.silence.silent) != 0 {
		t.Errorf("recovered %v, silent %v", r.talkers.judged, r.silence.silent)
	}
	for range 4 {
		r.Tick(ctx)
	}
	if got := rec.types(); len(got) != 1 || got[0] != "flow.v1.site_traffic_change ams1->lon1" || !rec.events[0].Time.Equal(end) {
		t.Errorf("after recovery: %v", got)
	}
	if !r.sites.judged.Equal(noon.Add(45 * time.Minute)) {
		t.Errorf("judged to %s", r.sites.judged)
	}
}

// TestStoredFromConsumer: flows are stored up to the oldest batch
// flow-writer has not acknowledged, and all of them when it has every one.
func TestStoredFromConsumer(t *testing.T) {
	_, js := natstest.RunJSConn(t)
	ctx := context.Background()
	stored := StoredFromConsumer(js)
	if _, err := stored(ctx); err == nil {
		t.Error("no stream, and no error")
	}
	if err := sink.Ensure(ctx, js, sink.StreamOpts{}, sink.ConsumerOpts{}); err != nil {
		t.Fatal(err)
	}
	until := func() time.Time {
		t.Helper()
		at, err := stored(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return at
	}
	recent := func(at time.Time) bool { return time.Since(at) < 5*time.Second && !at.After(time.Now()) }
	if at := until(); !recent(at) {
		t.Errorf("nothing sent: %s", at)
	}
	s, err := js.Stream(ctx, sink.StreamName)
	if err != nil {
		t.Fatal(err)
	}
	var sent []time.Time
	for range 3 {
		ack, err := js.Publish(ctx, sink.SubjectPrefix+".c1.x", []byte("batch"))
		if err != nil {
			t.Fatal(err)
		}
		m, err := s.GetMsg(ctx, ack.Sequence)
		if err != nil {
			t.Fatal(err)
		}
		sent = append(sent, m.Time)
		time.Sleep(5 * time.Millisecond)
	}
	if at := until(); !at.Equal(sent[0]) {
		t.Errorf("none taken: %s, want %s", at, sent[0])
	}
	c, err := js.Consumer(ctx, sink.StreamName, sink.WriterConsumer)
	if err != nil {
		t.Fatal(err)
	}
	batch, err := c.Fetch(3)
	if err != nil {
		t.Fatal(err)
	}
	var msgs []jetstream.Msg
	for m := range batch.Messages() {
		msgs = append(msgs, m)
	}
	if len(msgs) != 3 {
		t.Fatalf("%d messages: %v", len(msgs), batch.Error())
	}
	// The second, then the first, then the third.
	for i, want := range []struct {
		ack int
		at  time.Time
	}{{1, sent[0]}, {0, sent[2]}, {2, time.Time{}}} {
		if err := msgs[want.ack].DoubleAck(ctx); err != nil {
			t.Fatal(err)
		}
		at := until()
		if want.at.IsZero() && !recent(at) || !want.at.IsZero() && !at.Equal(want.at) {
			t.Errorf("step %d: stored until %s, want %s", i, at, want.at)
		}
	}
	// A batch the stream's limits dropped does not hold the time back.
	if _, err := js.Publish(ctx, sink.SubjectPrefix+".c1.x", []byte("lost")); err != nil {
		t.Fatal(err)
	}
	ack, err := js.Publish(ctx, sink.SubjectPrefix+".c1.x", []byte("kept"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Purge(ctx, jetstream.WithPurgeSequence(ack.Sequence)); err != nil {
		t.Fatal(err)
	}
	m, err := s.GetMsg(ctx, ack.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	if at := until(); !at.Equal(m.Time) {
		t.Errorf("after a drop: %s, want %s", at, m.Time)
	}
}

func TestPublishRefusesForeignTypes(t *testing.T) {
	_, js := natstest.RunJSConn(t)
	if _, err := NewPublisher(js).Publish(context.Background(), Event{Type: "com.example.other"}); err == nil {
		t.Error("published an unknown type")
	}
}
