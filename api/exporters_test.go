package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/jp2195/flowsvc/collector"
	"github.com/jp2195/flowsvc/query"
)

func TestExporterState(t *testing.T) {
	now := goldenTime()
	recentMiss, oldMiss := now.Add(-query.RecentWindow+time.Second), now.Add(-query.RecentWindow)
	sending := query.ExporterTraffic{Recent: true, SamplingRates: []uint64{1000}}
	unscaled := query.ExporterTraffic{Recent: true, SamplingRates: []uint64{0, 1000}}
	silent := query.ExporterTraffic{SamplingRates: []uint64{}}
	for _, c := range []struct {
		name string
		e    query.ExporterTraffic
		c    *collectorExporter
		want string
	}{
		{"sending, no collector", sending, nil, StateSending},
		{"sending, collector never missed", sending, &collectorExporter{TemplateMisses: 0}, StateSending},
		{"misses long ago", sending, &collectorExporter{TemplateMisses: 9, LastTemplateMiss: &oldMiss}, StateSending},
		{"misses now", sending, &collectorExporter{TemplateMisses: 9, LastTemplateMiss: &recentMiss}, StateMissingTemplates},
		{"silent because of misses", silent, &collectorExporter{LastTemplateMiss: &recentMiss}, StateMissingTemplates},
		{"silent", silent, nil, StateSilent},
		{"silent, collector fine", silent, &collectorExporter{Templates: 3}, StateSilent},
		{"no sampling rate", unscaled, nil, StateNoSamplingRate},
		{"no sampling rate and misses", unscaled, &collectorExporter{LastTemplateMiss: &recentMiss}, StateMissingTemplates},
	} {
		if got := exporterState(c.e, c.c, now); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// collectorStatus serves a /status body as flow-collector writes it: its
// exporters are collector.Exporter, so a renamed field there fails here.
func collectorStatus(t *testing.T, id string, exporters ...collector.Exporter) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"collector_id": id, "version": "test", "exporters": exporters})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/status" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/status"
}

func serverWithCollectors(t *testing.T, timeout time.Duration, urls ...string) *Server {
	t.Helper()
	s, err := NewServer(Options{Reference: fakeRef{}, Tokens: []Token{{Name: "test", Token: apiToken(testToken)}},
		Tenants:    map[string]Tenant{DefaultTenant: {Query: fakeQuerier{}}},
		Collectors: urls, CollectorTimeout: timeout, Logger: slog.New(slog.DiscardHandler)})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// TestPollCollectors: every configured collector is asked at once; those
// that fail, time out or are not collectors count as configured but not
// answering, and an exporter two collectors report is the later one's.
func TestPollCollectors(t *testing.T) {
	t0 := goldenTime()
	miss := t0.Add(-time.Minute)
	edge1 := collectorStatus(t, "edge-1",
		collector.Exporter{Addr: netip.MustParseAddr("192.0.2.1"), LastSeen: t0, Templates: 6, DecodeErrors: 2,
			TemplatesMissing: 3, LastTemplateMiss: &miss},
		collector.Exporter{Addr: netip.MustParseAddr("2001:db8::1"), LastSeen: t0, Templates: 0})
	edge2 := collectorStatus(t, "edge-2",
		collector.Exporter{Addr: netip.MustParseAddr("192.0.2.1"), LastSeen: t0.Add(time.Second), Templates: 2})
	stale := collectorStatus(t, "edge-3",
		collector.Exporter{Addr: netip.MustParseAddr("192.0.2.1"), LastSeen: t0.Add(-time.Hour), Templates: 99})
	failing := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "no", http.StatusInternalServerError)
	}))
	t.Cleanup(failing.Close)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status": "ok", "exporters": [{"addr": "192.0.2.1", "templates": 1}]}`))
	}))
	t.Cleanup(other.Close)
	release := make(chan struct{})
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(slow.Close)
	t.Cleanup(func() { close(release) })
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()

	s := serverWithCollectors(t, 300*time.Millisecond, edge1, failing.URL, edge2, other.URL, slow.URL, gone.URL, stale)
	start := time.Now()
	view := s.pollCollectors(context.Background())
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("took %s with a 300ms timeout", took)
	}
	if view.configured != 7 || view.answered != 3 {
		t.Errorf("configured %d, answered %d; want 7 and 3", view.configured, view.answered)
	}
	if e := view.exporters[netip.MustParseAddr("192.0.2.1")]; e.CollectorID != "edge-2" || e.Templates != 2 {
		t.Errorf("192.0.2.1 = %+v, want edge-2's later report", e)
	}
	if e := view.exporters[netip.MustParseAddr("2001:db8::1")]; e.CollectorID != "edge-1" || e.LastTemplateMiss != nil {
		t.Errorf("2001:db8::1 = %+v", e)
	}
	if len(view.exporters) != 2 {
		t.Errorf("%d exporters, want 2: %+v", len(view.exporters), view.exporters)
	}
	// Each field the API reads, read back from what the collector wrote.
	one := serverWithCollectors(t, time.Second, edge1).pollCollectors(context.Background())
	if e := one.exporters[netip.MustParseAddr("192.0.2.1")]; e.CollectorID != "edge-1" || !e.LastDatagram.Equal(t0) ||
		e.Templates != 6 || e.DecodeErrors != 2 || e.TemplateMisses != 3 || e.LastTemplateMiss == nil || !e.LastTemplateMiss.Equal(miss) {
		t.Errorf("edge-1's 192.0.2.1 = %+v", e)
	}
	if none := serverWithCollectors(t, 0).pollCollectors(context.Background()); none.configured != 0 || none.answered != 0 || len(none.exporters) != 0 {
		t.Errorf("no collectors: %+v", none)
	}
}

// TestExportersJoinTheCollectors: the exporter routes attach each
// collector's report to its exporter and derive the state from both; with
// the collector down every collector field is null, never an error.
func TestExportersJoinTheCollectors(t *testing.T) {
	t0 := goldenTime()
	miss := t0.Add(-time.Minute)
	up := collectorStatus(t, "edge-1",
		collector.Exporter{Addr: netip.MustParseAddr("192.0.2.1"), LastSeen: t0, Templates: 6, DecodeErrors: 2,
			TemplatesMissing: 1203, LastTemplateMiss: &miss},
		collector.Exporter{Addr: netip.MustParseAddr("192.0.2.97"), LastSeen: t0, Templates: 3})
	down := httptest.NewServer(http.NotFoundHandler())
	down.Close()

	get := func(s *Server, path string, v any) {
		t.Helper()
		rec := send(s, testToken, "GET", path, "")
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), v); err != nil {
			t.Fatal(err)
		}
	}
	summary := func(es []WireExporter) string {
		var out []string
		for _, e := range es {
			tmpl := "null"
			if e.Templates != nil {
				tmpl = strings.Repeat("t", *e.Templates)
			}
			out = append(out, e.ExporterIP+" "+e.State+" "+tmpl)
		}
		return strings.Join(out, ", ")
	}

	var list ExportersResponse
	get(serverWithCollectors(t, time.Second, up), "/v1/exporters", &list)
	if got, want := summary(list.Data),
		"192.0.2.1 missing_templates tttttt, 192.0.2.34 silent null, 192.0.2.97 no_sampling_rate ttt, 2001:db8:3::1 sending null"; got != want {
		t.Errorf("with the collector:\n %s\nwant\n %s", got, want)
	}
	if list.Meta.Collectors != (WireCollectorsCount{Configured: 1, Answered: 1}) {
		t.Errorf("meta.collectors = %+v", list.Meta.Collectors)
	}
	if e := list.Data[0]; e.CollectorID == nil || *e.CollectorID != "edge-1" || *e.TemplateMisses != 1203 || *e.DecodeErrors != 2 {
		t.Errorf("192.0.2.1 = %+v", e)
	}

	get(serverWithCollectors(t, time.Second, down.URL), "/v1/exporters", &list)
	if got, want := summary(list.Data),
		"192.0.2.1 sending null, 192.0.2.34 silent null, 192.0.2.97 no_sampling_rate null, 2001:db8:3::1 sending null"; got != want {
		t.Errorf("with the collector down:\n %s\nwant\n %s", got, want)
	}
	if list.Meta.Collectors != (WireCollectorsCount{Configured: 1, Answered: 0}) {
		t.Errorf("meta.collectors = %+v", list.Meta.Collectors)
	}

	var one ExporterResponse
	get(serverWithCollectors(t, time.Second, up), "/v1/exporters/192.0.2.1?window=6h", &one)
	if one.Data.State != StateMissingTemplates || one.Data.Templates == nil || len(one.Data.Series.FlowsPerSecond) != 3 {
		t.Errorf("one exporter: %+v", one.Data)
	}
}

// TestExporterRoutesReadTheirParameters: the window reaches the query
// parsed, the address unmapped; anything else is refused.
func TestExporterRoutesReadTheirParameters(t *testing.T) {
	rec := &recQuerier{}
	s, err := NewServer(Options{Reference: fakeRef{}, Tokens: []Token{{Name: "test", Token: apiToken(testToken)}},
		Tenants: map[string]Tenant{DefaultTenant: {Query: rec}}})
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{
		"/v1/exporters":                                  "list 1h0m0s",
		"/v1/exporters?window=7d":                        "list 168h0m0s",
		"/v1/exporters/192.0.2.1?window=10m":             "one 192.0.2.1 10m0s",
		"/v1/exporters/::ffff:192.0.2.1":                 "one 192.0.2.1 1h0m0s",
		"/v1/exporters/2001:db8::1/interfaces?window=2h": "interfaces 2001:db8::1 2h0m0s",
	} {
		rec.got = ""
		if r := send(s, testToken, "GET", path, ""); r.Code != 200 || rec.got != want {
			t.Errorf("%s: %d, asked %q, want %q", path, r.Code, rec.got, want)
		}
	}
	for path, msg := range map[string]string{
		"/v1/exporters?window=1s":                 "window",
		"/v1/exporters?window=1h&window=2h":       "given 2 times",
		"/v1/exporters?hours=1":                   "unknown parameter",
		"/v1/exporters/192.0.2.1?window=30d":      "window",
		"/v1/exporters/192.0.2.300/interfaces":    "ip:",
		"/v1/exporters/192.0.2.1/interfaces?w=1h": "unknown parameter",
	} {
		rec.got = ""
		r := send(s, testToken, "GET", path, "")
		if r.Code != 400 || !strings.Contains(errorOf(t, r).Message, msg) || rec.got != "" {
			t.Errorf("%s: %d %s (asked %q), want 400 mentioning %q", path, r.Code, r.Body, rec.got, msg)
		}
	}
}

// recQuerier records the exporter queries it is asked.
type recQuerier struct {
	fakeQuerier
	got string
}

func (q *recQuerier) Exporters(ctx context.Context, r query.ExportersRequest) (*query.Exporters, error) {
	q.got = "list " + r.Window.String()
	return q.fakeQuerier.Exporters(ctx, r)
}

func (q *recQuerier) Exporter(ctx context.Context, r query.ExporterRequest) (*query.ExporterDetail, error) {
	q.got = "one " + r.Exporter.String() + " " + r.Window.String()
	return q.fakeQuerier.Exporter(ctx, r)
}

func (q *recQuerier) ExporterInterfaces(ctx context.Context, r query.InterfacesRequest) (*query.Interfaces, error) {
	q.got = "interfaces " + r.Exporter.String() + " " + r.Window.String()
	return q.fakeQuerier.ExporterInterfaces(ctx, r)
}
