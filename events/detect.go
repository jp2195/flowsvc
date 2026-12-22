package events

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"net/netip"
	"slices"
	"strconv"
	"time"

	"github.com/jp2195/flowsvc/query"
)

// Source is where detectors read flows: *query.Q, the API's own queries.
type Source interface {
	Exporters(ctx context.Context, r query.ExportersRequest) (*query.Exporters, error)
	TopN(ctx context.Context, r query.TopNRequest) (*query.TopN, error)
}

// found is one detection: the event, and what to remember once it is
// published. Until then the detector remembers nothing, so an event that
// failed to publish is detected again next time.
type found struct {
	event Event
	done  func()
}

// SilenceConfig tunes exporter_silent and exporter_resumed. Zero values
// take the defaults.
type SilenceConfig struct {
	// After is how long an exporter sends nothing before it is silent.
	// Default 10m.
	After time.Duration `yaml:"after"`
	// SeenWithin is how far back an exporter must have sent flows to be
	// watched at all. Default 24h; at most query.MaxWindow.
	SeenWithin time.Duration `yaml:"seen_within"`
	// Every is how often exporters are checked. Default 1m.
	Every time.Duration `yaml:"every"`
}

func (c *SilenceConfig) defaults() error {
	c.After = cmp.Or(c.After, 10*time.Minute)
	c.SeenWithin = cmp.Or(c.SeenWithin, 24*time.Hour)
	c.Every = cmp.Or(c.Every, time.Minute)
	switch {
	case c.After < time.Minute:
		return fmt.Errorf("exporter_silence.after: at least 1m, as flows are counted by the minute")
	case c.SeenWithin <= c.After || c.SeenWithin > query.MaxWindow:
		return fmt.Errorf("exporter_silence.seen_within: longer than after, and at most %s", query.MaxWindow)
	case c.Every < time.Second:
		return fmt.Errorf("exporter_silence.every: at least 1s")
	}
	return nil
}

// silence detects exporters going silent and resuming. silent holds each
// silent exporter's reported last_seen.
type silence struct {
	cfg    SilenceConfig
	source string
	silent map[netip.Addr]time.Time
}

func newSilence(cfg SilenceConfig, source string) *silence {
	return &silence{cfg: cfg, source: source, silent: map[netip.Addr]time.Time{}}
}

// recover takes in an event read back from the stream, oldest first.
func (s *silence) recover(e Event, data json.RawMessage) {
	ip, err := netip.ParseAddr(e.Subject)
	if err != nil {
		return
	}
	switch e.Type {
	case ExporterSilent.CEType():
		var d ExporterSilentData
		if json.Unmarshal(data, &d) == nil {
			s.silent[ip] = d.LastSeen
		}
	case ExporterResumed.CEType():
		delete(s.silent, ip)
	}
}

func (s *silence) check(ctx context.Context, src Source, now time.Time) ([]found, bool, error) {
	ex, err := src.Exporters(ctx, query.ExportersRequest{Window: s.cfg.SeenWithin})
	if err != nil {
		return nil, false, err
	}
	return s.detect(ex, now), false, nil
}

// detect compares ex with what is known silent. An exporter's last flow
// is known to the nanosecond within query.RecentWindow and to the minute
// before it; at the minute, silence is counted from the minute's end, so
// an exporter is never called silent early.
func (s *silence) detect(ex *query.Exporters, now time.Time) []found {
	var out []found
	for _, e := range ex.Exporters {
		latest := e.LastSeen
		if !e.Recent {
			latest = e.LastSeen.Truncate(time.Minute).Add(time.Minute)
		}
		quiet := !latest.After(now.Add(-s.cfg.After))
		since, wasSilent := s.silent[e.IP]
		ip := e.IP
		switch {
		case quiet && !wasSilent:
			// To the minute, so every replica reports, and keys, the same.
			seen := e.LastSeen.Truncate(time.Minute).UTC()
			ev := newEvent(s.source, ExporterSilent, ip.String(), now, seen.Format(time.RFC3339), ExporterSilentData{
				Exporter: ip.String(), Name: e.Name, Site: e.Site, LastSeen: seen,
				SilentAfterSeconds: int64(s.cfg.After / time.Second),
			})
			out = append(out, found{ev, func() { s.silent[ip] = seen }})
		case !quiet && wasSilent:
			ev := newEvent(s.source, ExporterResumed, ip.String(), now, since.Format(time.RFC3339), ExporterResumedData{
				Exporter: ip.String(), Name: e.Name, Site: e.Site, SilentSince: since, LastSeen: e.LastSeen.UTC(),
				SilentSeconds: int64(e.LastSeen.Sub(since) / time.Second),
			})
			out = append(out, found{ev, func() { delete(s.silent, ip) }})
		}
	}
	return out
}

// WindowConfig is shared by the detectors that judge fixed windows.
type WindowConfig struct {
	// Window is the length of each window judged; windows start at whole
	// multiples of it, so every replica judges the same ones. Default 15m.
	Window time.Duration `yaml:"window"`
	// Settle is how long after a window ends it is judged. A flow is
	// counted when its flow-collector receives it, so this only has to
	// cover the collector's batching and clocks that differ. Default 2m.
	Settle time.Duration `yaml:"settle"`
}

func (c *WindowConfig) defaults(name string) error {
	c.Window = cmp.Or(c.Window, 15*time.Minute)
	c.Settle = cmp.Or(c.Settle, 2*time.Minute)
	switch {
	case c.Window < time.Minute || c.Window%time.Minute != 0:
		return fmt.Errorf("%s.window: whole minutes, at least 1m", name)
	case c.Settle < 0 || c.Settle >= c.Window:
		return fmt.Errorf("%s.settle: not negative, and shorter than window", name)
	}
	return nil
}

// due is the end of the newest window ready to judge at now.
func (c WindowConfig) due(now time.Time) time.Time {
	return now.Add(-c.Settle).Truncate(c.Window).UTC()
}

// maxCatchUp is how far back windows nobody judged are gone back for: what
// changed longer ago is history, not news.
const maxCatchUp = 24 * time.Hour

// next is the end of the window to judge after the one that ended at
// judged, and whether it is ready at now. With none judged, that is the
// newest ready.
func (c WindowConfig) next(judged, now time.Time) (time.Time, bool) {
	due := c.due(now)
	if judged.IsZero() {
		return due, true
	}
	end := judged.Truncate(c.Window).Add(c.Window).UTC()
	if oldest := due.Add(-maxCatchUp).Truncate(c.Window); end.Before(oldest) {
		end = oldest
	}
	return end, !end.After(due)
}

// TopTalkersConfig tunes top_talker_shift. Zero values take the defaults.
type TopTalkersConfig struct {
	WindowConfig `yaml:",inline"`
	// Limit is how many ASes make the top. Default 10.
	Limit int `yaml:"limit"`
}

func (c *TopTalkersConfig) defaults() error {
	c.Limit = cmp.Or(c.Limit, 10)
	if c.Limit < 1 || c.Limit > 100 {
		return fmt.Errorf("top_talkers.limit: 1 to 100")
	}
	return c.WindowConfig.defaults("top_talkers")
}

// talkerDims are the rankings top_talker_shift watches.
var talkerDims = []string{"src_as", "dst_as"}

// topTalkers detects ASes entering and leaving the top of each ranking.
// judged holds the end of the last window judged, per dimension.
type topTalkers struct {
	cfg    TopTalkersConfig
	source string
	judged map[string]time.Time
}

func newTopTalkers(cfg TopTalkersConfig, source string) *topTalkers {
	return &topTalkers{cfg: cfg, source: source, judged: map[string]time.Time{}}
}

// recover takes in an event read back from the stream, oldest first: its
// window has been judged.
func (t *topTalkers) recover(e Event) {
	if e.Type == TopTalkerShift.CEType() && slices.Contains(talkerDims, e.Subject) {
		t.judged[e.Subject] = e.Time.UTC()
	}
}

// check judges the next window of each ranking, and reports whether more
// are ready after it.
func (t *topTalkers) check(ctx context.Context, src Source, now time.Time) ([]found, bool, error) {
	var out []found
	more := false
	for _, dim := range talkerDims {
		end, ready := t.cfg.next(t.judged[dim], now)
		if !ready {
			continue
		}
		more = more || end.Before(t.cfg.due(now))
		cur := Window{From: end.Add(-t.cfg.Window), To: end}
		prev := Window{From: cur.From.Add(-t.cfg.Window), To: cur.From}
		top, err := t.rank(ctx, src, dim, cur)
		if err != nil {
			return out, false, err
		}
		before, err := t.rank(ctx, src, dim, prev)
		if err != nil {
			return out, false, err
		}
		dim := dim
		mark := func() { t.judged[dim] = end }
		f, ok := t.compare(dim, cur, prev, top, before)
		if !ok {
			// Nothing moved, or a window had no traffic to rank: judged
			// all the same.
			mark()
			continue
		}
		f.done = mark
		out = append(out, f)
	}
	return out, more, nil
}

// rank is the top ASes of dim over w, AS0 (no AS known) left out.
func (t *topTalkers) rank(ctx context.Context, src Source, dim string, w Window) ([]Talker, error) {
	res, err := src.TopN(ctx, query.TopNRequest{
		TimeRange: query.TimeRange{From: w.From, To: w.To}, Metric: query.MetricBPS, Dimensions: []string{dim},
		Filter: &query.Filter{Dimension: dim, Op: query.OpNotIn, Values: []json.RawMessage{json.RawMessage("0")}},
		Limit:  t.cfg.Limit,
	})
	if err != nil {
		return nil, fmt.Errorf("top talkers %s: %w", dim, err)
	}
	out := make([]Talker, 0, len(res.Rows))
	for i, r := range res.Rows {
		as, ok := asNumber(r.Key[0])
		if !ok {
			continue
		}
		out = append(out, Talker{AS: as, Rank: i + 1, BPS: r.Value})
	}
	return out, nil
}

// compare is the event for top against before, if an AS entered or left.
func (t *topTalkers) compare(dim string, cur, prev Window, top, before []Talker) (found, bool) {
	if len(top) == 0 || len(before) == 0 {
		return found{}, false
	}
	in := func(ts []Talker, as uint32) bool {
		return slices.ContainsFunc(ts, func(x Talker) bool { return x.AS == as })
	}
	entered, left := []Talker{}, []Talker{}
	for _, x := range top {
		if !in(before, x.AS) {
			entered = append(entered, x)
		}
	}
	for _, x := range before {
		if !in(top, x.AS) {
			left = append(left, x)
		}
	}
	if len(entered) == 0 && len(left) == 0 {
		return found{}, false
	}
	ev := newEvent(t.source, TopTalkerShift, dim, cur.To, cur.To.Format(time.RFC3339), TopTalkerShiftData{
		Dimension: dim, Limit: t.cfg.Limit, Window: cur, PreviousWindow: prev,
		Entered: entered, Left: left, Top: top, PreviousTop: before,
	})
	return found{event: ev}, true
}

// asNumber reads an AS from a top-N key, whatever integer type ClickHouse
// answered it as.
func asNumber(v any) (uint32, bool) {
	switch n := v.(type) {
	case uint32:
		return n, true
	case uint64:
		return uint32(n), n <= math.MaxUint32
	case int64:
		return uint32(n), n >= 0 && n <= math.MaxUint32
	case int:
		return uint32(n), n >= 0 && n <= math.MaxUint32
	case float64:
		return uint32(n), n >= 0 && n <= math.MaxUint32 && n == math.Trunc(n)
	case string:
		u, err := strconv.ParseUint(n, 10, 32)
		return uint32(u), err == nil
	}
	return 0, false
}

// SiteTrafficConfig tunes site_traffic_change. Zero values take the
// defaults.
type SiteTrafficConfig struct {
	WindowConfig `yaml:",inline"`
	// Baseline is how far back the window compared with lies. Default
	// 168h, a week, so a pair is compared with the same hour and weekday.
	Baseline time.Duration `yaml:"baseline"`
	// MinChange is the smallest change reported, as a fraction of the
	// baseline: 0.5 is up by half or down by half. Default 0.5.
	MinChange float64 `yaml:"min_change"`
	// MinBPS is the rate, in bits per second, one of the two windows must
	// reach for a pair to be reported at all. Default 10,000,000.
	MinBPS float64 `yaml:"min_bps"`
}

func (c *SiteTrafficConfig) defaults() error {
	c.Baseline = cmp.Or(c.Baseline, 7*24*time.Hour)
	c.MinChange = cmp.Or(c.MinChange, 0.5)
	c.MinBPS = cmp.Or(c.MinBPS, 10e6)
	if err := c.WindowConfig.defaults("site_traffic"); err != nil {
		return err
	}
	switch {
	case c.Baseline < c.Window || c.Baseline%c.Window != 0:
		return fmt.Errorf("site_traffic.baseline: a whole number of windows")
	case c.MinChange <= 0 || math.IsInf(c.MinChange, 0) || math.IsNaN(c.MinChange):
		return fmt.Errorf("site_traffic.min_change: a positive fraction, such as 0.5")
	case c.MinBPS < 0 || math.IsInf(c.MinBPS, 0) || math.IsNaN(c.MinBPS):
		return fmt.Errorf("site_traffic.min_bps: not negative")
	}
	return nil
}

// maxSitePairs bounds the pairs one window is read for.
const maxSitePairs = 1000

// siteTraffic detects traffic between two sites moving against a baseline.
type siteTraffic struct {
	cfg    SiteTrafficConfig
	source string
	// judged is the end of the last window judged, and last what it found.
	judged time.Time
	last   judgment
	// said is the end of the window each pair's newest event is about, by
	// subject.
	said map[string]time.Time
}

// judgment is the pairs whose traffic had moved over the window ending at
// end, against its baseline.
type judgment struct {
	end   time.Time
	moved map[sitePair]SiteTrafficChangeData
}

func newSiteTraffic(cfg SiteTrafficConfig, source string) *siteTraffic {
	return &siteTraffic{cfg: cfg, source: source, said: map[string]time.Time{}}
}

type sitePair struct{ src, dst string }

func (p sitePair) subject() string { return p.src + "->" + p.dst }

// recover takes in an event read back from the stream, oldest first. Its
// window may have had more events than were published, so the window before
// is the last one surely judged.
func (s *siteTraffic) recover(e Event) {
	if e.Type != SiteTrafficChange.CEType() {
		return
	}
	s.said[e.Subject] = e.Time.UTC()
	s.judged = e.Time.UTC().Add(-s.cfg.Window)
}

// check judges the next window, and reports whether more are ready after it.
// A pair is reported when its traffic starts to differ from the baseline by
// enough, or turns from up to down: not again in each window it stays so.
func (s *siteTraffic) check(ctx context.Context, src Source, now time.Time) ([]found, bool, error) {
	end, ready := s.cfg.next(s.judged, now)
	if !ready {
		return nil, false, nil
	}
	more := end.Before(s.cfg.due(now))
	before := s.last
	// With no window judged yet, nobody has heard of any change: each one
	// under way is reported.
	if prev := end.Add(-s.cfg.Window); !s.judged.IsZero() && !before.end.Equal(prev) {
		var err error
		if before, err = s.judge(ctx, src, prev); err != nil {
			return nil, false, err
		}
	}
	cur, err := s.judge(ctx, src, end)
	if err != nil {
		return nil, false, err
	}
	mark := func() { s.judged, s.last = end, cur }
	var out []found
	for _, p := range slices.SortedFunc(maps.Keys(cur.moved), func(a, b sitePair) int {
		return cmp.Or(cmp.Compare(a.src, b.src), cmp.Compare(a.dst, b.dst))
	}) {
		d := cur.moved[p]
		if was, ok := before.moved[p]; ok && (was.BPS > was.BaselineBPS) == (d.BPS > d.BaselineBPS) {
			continue
		}
		subject := p.subject()
		if s.said[subject].Equal(end) {
			continue
		}
		ev := newEvent(s.source, SiteTrafficChange, subject, end, end.Format(time.RFC3339), d)
		out = append(out, found{ev, func() { s.said[subject] = end }})
	}
	if len(out) == 0 {
		mark()
		return nil, more, nil
	}
	// The window is judged once the last of its events is published: they
	// are published in order, up to the first that fails.
	said := out[len(out)-1].done
	out[len(out)-1].done = func() {
		said()
		mark()
	}
	return out, more, nil
}

// judge reads the window ending at end and its baseline, and finds the pairs
// that moved.
func (s *siteTraffic) judge(ctx context.Context, src Source, end time.Time) (judgment, error) {
	cur := Window{From: end.Add(-s.cfg.Window), To: end}
	base := Window{From: cur.From.Add(-s.cfg.Baseline), To: cur.To.Add(-s.cfg.Baseline)}
	now, total, err := s.pairs(ctx, src, cur)
	if err != nil {
		return judgment{}, err
	}
	then, baseTotal, err := s.pairs(ctx, src, base)
	if err != nil {
		return judgment{}, err
	}
	return judgment{end, s.compare(cur, base, now, then, total, baseTotal)}, nil
}

// pairs is the rate of every pair of known sites over w, and of all of
// them together.
func (s *siteTraffic) pairs(ctx context.Context, src Source, w Window) (map[sitePair]float64, float64, error) {
	none := []json.RawMessage{json.RawMessage(`""`)}
	res, err := src.TopN(ctx, query.TopNRequest{
		TimeRange: query.TimeRange{From: w.From, To: w.To}, Metric: query.MetricBPS,
		Dimensions: []string{"src_site", "dst_site"},
		Filter: &query.Filter{And: []query.Filter{
			{Dimension: "src_site", Op: query.OpNotIn, Values: none},
			{Dimension: "dst_site", Op: query.OpNotIn, Values: none},
		}},
		Limit: maxSitePairs,
	})
	if err != nil {
		return nil, 0, fmt.Errorf("site traffic: %w", err)
	}
	out := make(map[sitePair]float64, len(res.Rows))
	for _, r := range res.Rows {
		a, _ := r.Key[0].(string)
		b, _ := r.Key[1].(string)
		out[sitePair{a, b}] = r.Value
	}
	return out, res.Total, nil
}

// compare is the pairs that moved between base and cur. A baseline window with no
// traffic between known sites at all is no baseline: flows did not reach
// back that far, or sites were not yet loaded, and every pair would read as
// new.
func (s *siteTraffic) compare(cur, base Window, now, then map[sitePair]float64, total, baseTotal float64) map[sitePair]SiteTrafficChangeData {
	if baseTotal == 0 || total == 0 {
		return nil
	}
	keys := make([]sitePair, 0, len(now)+len(then))
	for p := range now {
		keys = append(keys, p)
	}
	for p := range then {
		if _, ok := now[p]; !ok {
			keys = append(keys, p)
		}
	}
	out := map[sitePair]SiteTrafficChangeData{}
	for _, p := range keys {
		v, b := now[p], then[p]
		if max(v, b) < s.cfg.MinBPS {
			continue
		}
		var change *float64
		if b > 0 {
			c := (v - b) / b
			if math.Abs(c) < s.cfg.MinChange {
				continue
			}
			change = &c
		}
		out[p] = SiteTrafficChangeData{
			SrcSite: p.src, DstSite: p.dst, Window: cur, BaselineWindow: base, BPS: v, BaselineBPS: b, Change: change,
		}
	}
	return out
}
