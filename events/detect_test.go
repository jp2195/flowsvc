package events

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jp2195/flowsvc/query"
)

// fakeSource answers Exporters with exporters, and TopN from ranks, by
// dimensions and window start: each a list of key and rate.
type fakeSource struct {
	exporters []query.ExporterTraffic
	ranks     map[string][]query.Row
	asked     []query.TopNRequest
	fail      error
}

func rankKey(dims []string, from time.Time) string {
	return strings.Join(dims, ",") + "@" + from.UTC().Format(time.RFC3339)
}

func (f *fakeSource) Exporters(_ context.Context, r query.ExportersRequest) (*query.Exporters, error) {
	if f.fail != nil {
		return nil, f.fail
	}
	return &query.Exporters{Exporters: f.exporters}, nil
}

func (f *fakeSource) TopN(_ context.Context, r query.TopNRequest) (*query.TopN, error) {
	if f.fail != nil {
		return nil, f.fail
	}
	f.asked = append(f.asked, r)
	rows := f.ranks[rankKey(r.Dimensions, r.TimeRange.From)]
	total := 0.0
	for _, x := range rows {
		total += x.Value
	}
	if len(rows) > r.Limit {
		rows = rows[:r.Limit]
	}
	return &query.TopN{Rows: rows, Total: total}, nil
}

// fakePub records what is published, dropping repeated ids within the
// test as JetStream does within its duplicate window; fail fails the next
// publish.
type fakePub struct {
	events []Event
	seen   map[string]bool
	fail   int
}

func (p *fakePub) Publish(_ context.Context, e Event) (bool, error) {
	if p.fail > 0 {
		p.fail--
		return false, errors.New("nats down")
	}
	if p.seen == nil {
		p.seen = map[string]bool{}
	}
	if p.seen[e.ID] {
		return false, nil
	}
	p.seen[e.ID] = true
	p.events = append(p.events, e)
	return true, nil
}

func (p *fakePub) types() []string {
	out := []string{}
	for _, e := range p.events {
		out = append(out, e.Type+" "+e.Subject)
	}
	return out
}

func defaults(t *testing.T) Config {
	t.Helper()
	var c Config
	if err := c.Defaults(); err != nil {
		t.Fatal(err)
	}
	return c
}

func newTestRunner(t *testing.T, cfg Config, src Source, pub Publish, now *time.Time) *Runner {
	r := NewRunner(cfg, src, func(context.Context) (time.Time, error) { return *now, nil }, pub, slog.New(slog.DiscardHandler), Hooks{})
	r.now = func() time.Time { return *now }
	return r
}

func TestConfigDefaults(t *testing.T) {
	c := defaults(t)
	if c.Source != "/flowsvc" || c.ExporterSilent.After != 10*time.Minute || c.ExporterSilent.SeenWithin != 24*time.Hour ||
		c.TopTalkers.Window != 15*time.Minute || c.TopTalkers.Limit != 10 || c.TopTalkers.Settle != 2*time.Minute ||
		c.SiteTraffic.Baseline != 7*24*time.Hour || c.SiteTraffic.MinChange != 0.5 || c.SiteTraffic.MinBPS != 10e6 {
		t.Errorf("defaults: %+v", c)
	}
	for name, bad := range map[string]Config{
		"source":         {Source: "not a uri"},
		"after":          {ExporterSilent: SilenceConfig{After: time.Second}},
		"seen within":    {ExporterSilent: SilenceConfig{SeenWithin: 30 * 24 * time.Hour}},
		"window":         {TopTalkers: TopTalkersConfig{WindowConfig: WindowConfig{Window: 90 * time.Second}}},
		"settle":         {TopTalkers: TopTalkersConfig{WindowConfig: WindowConfig{Settle: 20 * time.Minute}}},
		"limit":          {TopTalkers: TopTalkersConfig{Limit: 101}},
		"baseline":       {SiteTraffic: SiteTrafficConfig{Baseline: 20 * time.Minute}},
		"min change":     {SiteTraffic: SiteTrafficConfig{MinChange: -1}},
		"negative floor": {SiteTraffic: SiteTrafficConfig{MinBPS: -1}},
	} {
		if err := bad.Defaults(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestEventEnvelope(t *testing.T) {
	at := time.Date(2026, 12, 21, 10, 15, 0, 0, time.FixedZone("x", 3600))
	e := newEvent("/flowsvc/eu", TopTalkerShift, "src_as", at, "k", map[string]int{"a": 1})
	b, err := e.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"specversion": "1.0", "id": e.ID, "source": "/flowsvc/eu", "type": "flow.v1.top_talker_shift",
		"subject": "src_as", "time": "2026-12-21T09:15:00Z", "datacontenttype": "application/json",
		"data": map[string]any{"a": float64(1)},
	}
	if fmt.Sprint(m) != fmt.Sprint(want) {
		t.Errorf("envelope\n got %v\nwant %v", m, want)
	}
	if len(e.ID) != 32 {
		t.Errorf("id %q", e.ID)
	}
	// The id depends on what is reported, not on when it was found.
	if again := newEvent("/flowsvc/eu", TopTalkerShift, "src_as", at.Add(time.Hour), "k", nil); again.ID != e.ID {
		t.Error("the same detection has another id")
	}
	for _, other := range []Event{
		newEvent("/flowsvc/eu", TopTalkerShift, "dst_as", at, "k", nil),
		newEvent("/flowsvc/eu", TopTalkerShift, "src_as", at, "k2", nil),
		newEvent("/flowsvc/eu", SiteTrafficChange, "src_as", at, "k", nil),
		newEvent("/flowsvc/us", TopTalkerShift, "src_as", at, "k", nil),
	} {
		if other.ID == e.ID {
			t.Errorf("%s %s: same id as another detection", other.Type, other.Subject)
		}
	}
	if eventID(ExporterSilent, "ab", "c") == eventID(ExporterSilent, "a", "bc") {
		t.Error("parts are not delimited")
	}
	for _, ty := range Types {
		if got, ok := typeOf(ty.CEType()); !ok || got != ty {
			t.Errorf("typeOf(%s) = %s, %v", ty.CEType(), got, ok)
		}
		if ty.Subject() != "events.flow.v1."+string(ty) {
			t.Errorf("subject %s", ty.Subject())
		}
	}
}

func TestExporterSilence(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 30, 0, time.UTC)
	a, b := netip.MustParseAddr("192.0.2.1"), netip.MustParseAddr("2001:db8::7")
	src := &fakeSource{exporters: []query.ExporterTraffic{
		// Sending: its last flow 20s ago.
		{IP: a, Name: "edge1", Site: "ams1", LastSeen: now.Add(-20 * time.Second), Recent: true},
		// Its last flow in the minute starting 11:50: silent since that
		// minute ended, 9m30s ago. Not yet.
		{IP: b, LastSeen: time.Date(2026, 12, 21, 11, 50, 0, 0, time.UTC)},
	}}
	pub := &fakePub{}
	r := newTestRunner(t, defaults(t), src, pub, &now)
	r.Tick(context.Background())
	if len(pub.events) != 0 {
		t.Fatalf("early: %v", pub.types())
	}

	// A minute on, the next check: 10m30s since that minute ended.
	now = now.Add(time.Minute)
	r.Tick(context.Background())
	if got := pub.types(); !slices.Equal(got, []string{"flow.v1.exporter_silent 2001:db8::7"}) {
		t.Fatalf("silent: %v", got)
	}
	d := pub.events[0].Data.(ExporterSilentData)
	if d.Exporter != "2001:db8::7" || !d.LastSeen.Equal(time.Date(2026, 12, 21, 11, 50, 0, 0, time.UTC)) || d.SilentAfterSeconds != 600 {
		t.Errorf("silent data %+v", d)
	}

	// Still silent: said once.
	now = now.Add(5 * time.Minute)
	r.Tick(context.Background())
	if len(pub.events) != 1 {
		t.Fatalf("repeated: %v", pub.types())
	}

	// It sends again; a resumed event, once.
	src.exporters[1] = query.ExporterTraffic{IP: b, LastSeen: now.Add(-3 * time.Second), Recent: true}
	now = now.Add(time.Minute)
	r.Tick(context.Background())
	now = now.Add(time.Minute)
	r.Tick(context.Background())
	if got := pub.types(); !slices.Equal(got, []string{"flow.v1.exporter_silent 2001:db8::7", "flow.v1.exporter_resumed 2001:db8::7"}) {
		t.Fatalf("resumed: %v", got)
	}
	rd := pub.events[1].Data.(ExporterResumedData)
	if !rd.SilentSince.Equal(d.LastSeen) || rd.SilentSeconds != int64(rd.LastSeen.Sub(rd.SilentSince)/time.Second) || rd.SilentSeconds < 600 {
		t.Errorf("resumed data %+v", rd)
	}
}

// TestSilenceRetriesAFailedPublish: an event that could not be published
// is found again, and the state moves only once it is.
func TestSilenceRetriesAFailedPublish(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	src := &fakeSource{exporters: []query.ExporterTraffic{{IP: netip.MustParseAddr("192.0.2.9"), LastSeen: now.Add(-time.Hour)}}}
	pub := &fakePub{fail: 1}
	r := newTestRunner(t, defaults(t), src, pub, &now)
	r.Tick(context.Background())
	if len(pub.events) != 0 || len(r.silence.silent) != 0 {
		t.Fatalf("after a failed publish: %v %v", pub.types(), r.silence.silent)
	}
	now = now.Add(retryAfter)
	r.Tick(context.Background())
	if len(pub.events) != 1 || len(r.silence.silent) != 1 {
		t.Fatalf("retried: %v %v", pub.types(), r.silence.silent)
	}
}

func rows(kv ...any) []query.Row {
	var out []query.Row
	for i := 0; i < len(kv); i += 2 {
		out = append(out, query.Row{Key: []any{kv[i]}, Value: kv[i+1].(float64)})
	}
	return out
}

func TestTopTalkerShift(t *testing.T) {
	cfg := defaults(t)
	cfg.TopTalkers.Limit = 3
	// 12:17:10, less 2m to settle, is in the window ending 12:15.
	now := time.Date(2026, 12, 21, 12, 17, 10, 0, time.UTC)
	cur, prev := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC), time.Date(2026, 12, 21, 11, 45, 0, 0, time.UTC)
	src := &fakeSource{ranks: map[string][]query.Row{
		rankKey([]string{"src_as"}, cur):  rows(uint32(64496), 9e9, uint32(64500), 5e9, uint32(64511), 1e9),
		rankKey([]string{"src_as"}, prev): rows(uint32(64496), 8e9, uint32(64511), 4e9, uint32(64502), 2e9),
		rankKey([]string{"dst_as"}, cur):  rows(uint32(64499), 3e9),
		rankKey([]string{"dst_as"}, prev): rows(uint32(64499), 3e9),
	}}
	pub := &fakePub{}
	r := newTestRunner(t, cfg, src, pub, &now)
	r.Tick(context.Background())
	if got := pub.types(); !slices.Equal(got, []string{"flow.v1.top_talker_shift src_as"}) {
		t.Fatalf("events: %v", got)
	}
	e := pub.events[0]
	d := e.Data.(TopTalkerShiftData)
	if !e.Time.Equal(cur.Add(15*time.Minute)) || !d.Window.From.Equal(cur) || !d.PreviousWindow.From.Equal(prev) || d.Limit != 3 {
		t.Errorf("windows: %s %+v", e.Time, d)
	}
	if fmt.Sprint(d.Entered) != "[{64500 2 5e+09}]" || fmt.Sprint(d.Left) != "[{64502 3 2e+09}]" || len(d.Top) != 3 || len(d.PreviousTop) != 3 {
		t.Errorf("entered %v left %v top %v prev %v", d.Entered, d.Left, d.Top, d.PreviousTop)
	}
	// AS0 is never ranked.
	for _, a := range src.asked {
		if a.Dimensions[0] != "src_as" && a.Dimensions[0] != "dst_as" {
			continue
		}
		if a.Filter == nil || a.Filter.Op != query.OpNotIn || string(a.Filter.Values[0]) != "0" {
			t.Errorf("asked without leaving out AS0: %+v", a.Filter)
		}
	}

	// The same window is judged once, however often it is checked; the
	// next when it is due. Each judgment asks for two windows of each of
	// the two rankings, and of the site pairs.
	asked := len(src.asked)
	now = now.Add(windowCheck)
	r.Tick(context.Background())
	if len(src.asked) != asked || len(pub.events) != 1 {
		t.Errorf("judged again: %d asks, %v", len(src.asked)-asked, pub.types())
	}
	now = now.Add(15 * time.Minute)
	r.Tick(context.Background())
	if len(src.asked) != asked+6 {
		t.Errorf("next window: %d asks", len(src.asked)-asked)
	}
}

func TestTopTalkersNeedTrafficInBothWindows(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 17, 10, 0, time.UTC)
	cur := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	src := &fakeSource{ranks: map[string][]query.Row{rankKey([]string{"src_as"}, cur): rows(uint32(64496), 9e9)}}
	pub := &fakePub{}
	newTestRunner(t, defaults(t), src, pub, &now).Tick(context.Background())
	if len(pub.events) != 0 {
		t.Errorf("a window with no traffic is not a shift: %v", pub.types())
	}
}

func pairs(kv ...any) []query.Row {
	var out []query.Row
	for i := 0; i < len(kv); i += 3 {
		out = append(out, query.Row{Key: []any{kv[i], kv[i+1]}, Value: kv[i+2].(float64)})
	}
	return out
}

func TestSiteTrafficChange(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 17, 10, 0, time.UTC)
	cur := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	week := cur.Add(-7 * 24 * time.Hour)
	dims := []string{"src_site", "dst_site"}
	src := &fakeSource{ranks: map[string][]query.Row{
		rankKey(dims, cur): pairs(
			"ams1", "fra1", 30e6, // up 200% from 10 Mb/s
			"ams1", "lon1", 12e6, // up 20%: under min_change
			"fra1", "ams1", 4e6, // down 60% but under min_bps both times
			"lon1", "nyc1", 50e6, // new since the baseline
		),
		rankKey(dims, week): pairs(
			"ams1", "fra1", 10e6,
			"ams1", "lon1", 10e6,
			"fra1", "ams1", 9e6,
			"nyc1", "sfo1", 40e6, // gone
		),
	}}
	pub := &fakePub{}
	r := newTestRunner(t, defaults(t), src, pub, &now)
	r.Tick(context.Background())
	want := []string{
		"flow.v1.site_traffic_change ams1->fra1",
		"flow.v1.site_traffic_change lon1->nyc1",
		"flow.v1.site_traffic_change nyc1->sfo1",
	}
	if got := pub.types(); !slices.Equal(got, want) {
		t.Fatalf("events\n got %v\nwant %v", got, want)
	}
	up := pub.events[0].Data.(SiteTrafficChangeData)
	if up.Change == nil || *up.Change != 2 || up.BPS != 30e6 || up.BaselineBPS != 10e6 || !up.BaselineWindow.From.Equal(week) {
		t.Errorf("ams1->fra1 %+v", up)
	}
	if n := pub.events[1].Data.(SiteTrafficChangeData); n.Change != nil || n.BaselineBPS != 0 {
		t.Errorf("new pair %+v", n)
	}
	if g := pub.events[2].Data.(SiteTrafficChangeData); g.Change == nil || *g.Change != -1 || g.BPS != 0 {
		t.Errorf("gone pair %+v", g)
	}
	// Pairs with an unknown site are never asked for.
	for _, a := range src.asked {
		if a.Dimensions[0] != "src_site" {
			continue
		}
		if a.Filter == nil || len(a.Filter.And) != 2 {
			t.Errorf("asked without leaving out unknown sites: %+v", a.Filter)
		}
	}
}

// TestSiteTrafficNeedsABaseline: with no traffic between sites a week ago
// (a deployment younger than that), every pair would be new; none is said.
func TestSiteTrafficNeedsABaseline(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 17, 10, 0, time.UTC)
	cur := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	src := &fakeSource{ranks: map[string][]query.Row{rankKey([]string{"src_site", "dst_site"}, cur): pairs("ams1", "fra1", 90e6)}}
	pub := &fakePub{}
	newTestRunner(t, defaults(t), src, pub, &now).Tick(context.Background())
	if len(pub.events) != 0 {
		t.Errorf("no baseline: %v", pub.types())
	}
}

// TestFailedChecksRetryLater: a source that fails is asked again after
// retryAfter, not on every tick.
func TestFailedChecksRetryLater(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 17, 10, 0, time.UTC)
	src := &fakeSource{fail: errors.New("clickhouse down")}
	var checks []string
	stored := func(context.Context) (time.Time, error) { return now, nil }
	r := NewRunner(defaults(t), src, stored, &fakePub{}, slog.New(slog.DiscardHandler), Hooks{
		Checked: func(d string, _ time.Duration, err error) {
			if err != nil {
				checks = append(checks, d)
			}
		},
	})
	r.now = func() time.Time { return now }
	r.Tick(context.Background())
	now = now.Add(retryAfter / 2)
	r.Tick(context.Background())
	if len(checks) != 3 {
		t.Fatalf("checks %v", checks)
	}
	now = now.Add(retryAfter)
	src.fail = nil
	r.Tick(context.Background())
	if len(checks) != 3 {
		t.Errorf("checks after recovery %v", checks)
	}
}

// TestLateFlowsAreNotSilence: with flow-writer stopped, no exporter's newest
// stored flow moves. That is not silence, nor traffic gone, however long it
// lasts; when the writer is back, what happened meanwhile is judged.
func TestLateFlowsAreNotSilence(t *testing.T) {
	start := time.Date(2026, 12, 21, 12, 17, 10, 0, time.UTC)
	now, stored := start, start
	ip := netip.MustParseAddr("192.0.2.1")
	src := &fakeSource{exporters: []query.ExporterTraffic{{IP: ip, LastSeen: start.Add(-5 * time.Second), Recent: true}}}
	pub := &fakePub{}
	var said time.Time
	var storedErr error
	r := NewRunner(defaults(t), src, func(context.Context) (time.Time, error) { return stored, storedErr }, pub,
		slog.New(slog.DiscardHandler), Hooks{Stored: func(until time.Time) { said = until }})
	r.now = func() time.Time { return now }
	r.Tick(context.Background())
	asked := len(src.asked)

	now = start.Add(2 * time.Hour)
	src.exporters[0].LastSeen, src.exporters[0].Recent = start.Truncate(time.Minute), false
	r.Tick(context.Background())
	if len(pub.events) != 0 || len(src.asked) != asked || !said.Equal(start) {
		t.Fatalf("with the writer stopped: %v, %d windows read, stored until %s", pub.types(), len(src.asked)-asked, said)
	}

	// Not knowing how far flows are stored is a failed check, not silence.
	storedErr = errors.New("nats down")
	now = now.Add(time.Minute)
	r.Tick(context.Background())
	if len(pub.events) != 0 {
		t.Fatalf("not knowing: %v", pub.types())
	}

	// Everything is stored again, and the exporter really had stopped.
	storedErr = nil
	now = now.Add(time.Minute)
	stored = now
	r.Tick(context.Background())
	if got := pub.types(); !slices.Equal(got, []string{"flow.v1.exporter_silent 192.0.2.1"}) {
		t.Errorf("caught up: %v", got)
	}
}

// TestMissedWindowsAreJudged: windows that came due while nothing could be
// judged are judged in order, one a tick, back to maxCatchUp.
func TestMissedWindowsAreJudged(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 17, 10, 0, time.UTC)
	at := func(h, m int) time.Time { return time.Date(2026, 12, 21, h, m, 0, 0, time.UTC) }
	dim := []string{"src_as"}
	src := &fakeSource{ranks: map[string][]query.Row{}}
	for w := at(11, 45); w.Before(at(14, 0)); w = w.Add(15 * time.Minute) {
		src.ranks[rankKey(dim, w)] = rows(uint32(64496), 9e9)
	}
	// A visitor in the window from 12:30, gone by the next.
	src.ranks[rankKey(dim, at(12, 30))] = rows(uint32(64496), 9e9, uint32(64500), 5e9)
	pub := &fakePub{}
	r := newTestRunner(t, defaults(t), src, pub, &now)
	r.Tick(context.Background())
	now = at(14, 2)
	for range 7 {
		r.Tick(context.Background())
	}
	var ends []string
	for _, e := range pub.events {
		ends = append(ends, e.Time.Format("15:04"))
	}
	if !slices.Equal(ends, []string{"12:45", "13:00"}) || !r.talkers.judged["src_as"].Equal(at(14, 0)) {
		t.Errorf("shifts at %v, judged to %s", ends, r.talkers.judged["src_as"])
	}
	asked := len(src.asked)
	r.Tick(context.Background())
	if len(src.asked) != asked {
		t.Error("caught up, and still judging")
	}

	c := defaults(t).TopTalkers.WindowConfig
	if end, ready := c.next(at(14, 0).Add(-72*time.Hour), at(14, 2)); !ready || !end.Equal(at(14, 0).Add(-maxCatchUp)) {
		t.Errorf("after three days: %s %v", end, ready)
	}
	if _, ready := c.next(at(14, 0), at(14, 16)); ready {
		t.Error("ready before it settled")
	}
}

// TestSiteTrafficChangeIsSaidOnce: a pair that stays changed is reported
// when it changes, again when it turns the other way, and again when it
// changes after having been back to normal.
func TestSiteTrafficChangeIsSaidOnce(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 2, 10, 0, time.UTC)
	dims := []string{"src_site", "dst_site"}
	src := &fakeSource{ranks: map[string][]query.Row{}}
	from := time.Date(2026, 12, 21, 11, 45, 0, 0, time.UTC)
	for i, bps := range []float64{30e6, 30e6, 4e6, 4e6, 10e6, 30e6} {
		w := from.Add(time.Duration(i) * 15 * time.Minute)
		src.ranks[rankKey(dims, w)] = pairs("ams1", "fra1", bps, "ams1", "lon1", 10e6)
		src.ranks[rankKey(dims, w.Add(-7*24*time.Hour))] = pairs("ams1", "fra1", 10e6, "ams1", "lon1", 10e6)
	}
	pub := &fakePub{}
	r := newTestRunner(t, defaults(t), src, pub, &now)
	for range 6 {
		r.Tick(context.Background())
		now = now.Add(15 * time.Minute)
	}
	var got []string
	for _, e := range pub.events {
		got = append(got, fmt.Sprintf("%s %.1f", e.Time.Format("15:04"), *e.Data.(SiteTrafficChangeData).Change))
	}
	if want := []string{"12:00 2.0", "12:30 -0.6", "13:15 2.0"}; !slices.Equal(got, want) {
		t.Errorf("said %v, want %v", got, want)
	}
}

func TestASNumber(t *testing.T) {
	for _, v := range []any{uint32(64496), uint64(64496), int64(64496), 64496, float64(64496), "64496"} {
		if n, ok := asNumber(v); !ok || n != 64496 {
			t.Errorf("%T %v: %d %v", v, v, n, ok)
		}
	}
	for _, v := range []any{int64(-1), uint64(1 << 33), 1.5, "x", nil} {
		if _, ok := asNumber(v); ok {
			t.Errorf("%T %v: accepted", v, v)
		}
	}
}
