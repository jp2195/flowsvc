package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"time"

	"github.com/jp2195/flowsvc/query"
	"github.com/jp2195/flowsvc/refdata"
)

// fakeQuerier answers from goldens, or fails as its request asks: limit 49
// is refused as the caller's fault, limit 50 fails as the database's.
type fakeQuerier struct{}

// errDatabase carries a credential the way a driver's URL error does, which
// is the shape redact.Err scrubs.
var errDatabase = fmt.Errorf("query: timeseries: %w", &url.Error{
	Op: "dial", URL: "clickhouse://u:hunter2@10.0.0.9:9000/flows", Err: errors.New("connection refused")})

func (fakeQuerier) Timeseries(_ context.Context, r query.TimeseriesRequest) (*query.Timeseries, error) {
	switch r.Limit {
	case 47:
		return nil, fmt.Errorf("query: timeseries: %w", &query.QuotaError{Err: errDatabase})
	case 48:
		return nil, fmt.Errorf("query: timeseries: %w", &query.LimitError{Limit: "rows read", Err: errDatabase})
	case 49:
		return nil, invalidErr
	case 50:
		return nil, errDatabase
	}
	ts := goldenTimeseries()
	return &ts, nil
}

var invalidErr = func() error {
	_, err := query.New(nil, "flows").Timeseries(context.Background(), query.TimeseriesRequest{Granularity: "2m"})
	return err
}()

func goldenTime() time.Time { return time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC) }

func rawValues(vals ...any) []json.RawMessage {
	out := make([]json.RawMessage, len(vals))
	for i, v := range vals {
		out[i], _ = json.Marshal(v)
	}
	return out
}

// goldenTimeseries has every kind of key and an other series.
func goldenTimeseries() query.Timeseries {
	t0 := goldenTime()
	return query.Timeseries{
		Source: query.SourceRollup1m, Granularity: "5m", From: t0, To: t0.Add(10 * time.Minute),
		Metric: query.MetricBPS, Dimensions: []string{"src_as", "exporter_ip"},
		Timestamps: []time.Time{t0, t0.Add(5 * time.Minute)},
		Series: []query.Series{
			{Key: []any{uint64(64496), "192.0.2.1"}, Values: []float64{1200.5, 0}},
			{Key: []any{uint64(64497), "2001:db8::1"}, Values: []float64{0, 8}},
			{Other: true, Values: []float64{1, 2}},
		},
	}
}

// goldenTotal is a total with no dimensions and no traffic.
func goldenTotal() query.Timeseries {
	t0 := goldenTime()
	return query.Timeseries{
		Source: query.SourceRaw, Granularity: "10s", From: t0, To: t0.Add(10 * time.Second),
		Metric: query.MetricFlows, Dimensions: []string{},
		Timestamps: []time.Time{t0}, Series: []query.Series{},
	}
}

func (fakeQuerier) TopN(_ context.Context, r query.TopNRequest) (*query.TopN, error) {
	if r.Limit == 999 {
		return nil, errDatabase
	}
	t := goldenTopN()
	return &t, nil
}

func (fakeQuerier) Sankey(_ context.Context, r query.SankeyRequest) (*query.Sankey, error) {
	if r.Limit == 499 {
		return nil, invalidErr
	}
	sk := goldenSankey()
	return &sk, nil
}

func goldenTopN() query.TopN {
	other := 12.5
	return query.TopN{
		Source: query.SourceRollup1h, From: goldenTime(), To: goldenTime().Add(time.Hour), Metric: query.MetricBytes,
		Dimensions: []string{"src_as", "dst_addr"},
		Rows: []query.Row{
			{Key: []any{uint64(64496), "203.0.113.1"}, Value: 3000},
			{Key: []any{uint64(64497), "2001:db8::2"}, Value: 500},
		},
		Other: &other, Total: 3512.5,
	}
}

func goldenSankey() query.Sankey {
	return query.Sankey{
		Source: query.SourceRaw, From: goldenTime(), To: goldenTime().Add(time.Hour), Metric: query.MetricFlows,
		Dimensions: []string{"src_site", "dst_as"},
		Nodes:      []query.Node{{Dimension: "src_site", Value: "ams1"}, {Dimension: "dst_as", Value: uint64(64511)}},
		Links:      []query.Link{{Source: 0, Target: 1, Value: 7}},
		Total:      7,
	}
}

func (fakeQuerier) Flows(_ context.Context, r query.FlowsRequest) (*query.Flows, error) {
	if r.Limit == 999 {
		return nil, errDatabase
	}
	f := goldenFlows()
	return &f, nil
}

func goldenFlows() query.Flows {
	t0 := goldenTime().Add(123456789)
	return query.Flows{
		From: goldenTime(), To: goldenTime().Add(time.Hour), NextCursor: "eyJ0IjoxfQ",
		Flows: []query.Flow{
			{Time: t0, FlowStart: t0.Add(-time.Second), FlowEnd: t0, ExporterIP: "192.0.2.1", ExporterName: "edge1",
				ExporterSite: "ams1", FlowType: "ipfix", SrcAddr: "198.51.100.7", DstAddr: "2001:db8::9",
				SrcPort: 51515, DstPort: 443, Proto: 6, TCPFlags: 27, Bytes: 4500000, Packets: 3000, SamplingRate: 1000,
				InIf: 10, OutIf: 20, SrcAS: 64496, DstAS: 64511, SrcSite: "ams1", DstSite: "", NextHop: "192.0.2.254",
				SrcVLAN: 100, DstVLAN: 200},
			{Time: t0, FlowStart: t0, FlowEnd: t0, ExporterIP: "2001:db8::1", FlowType: "sflow_v5",
				SrcAddr: "2001:db8::2", DstAddr: "2001:db8::3", NextHop: "::"},
		},
	}
}

// fakeRef answers reference listings from goldens, and records writes in
// rec when it is set.
type fakeRef struct {
	err error
	rec *recWriter
}

// recWriter records what was written and by whom.
type recWriter struct {
	by, op string
	set    refdata.Set
	source string
	err    error
	warn   error
}

func (f fakeRef) Write(by string) ReferenceWriter {
	if f.rec == nil {
		return &recWriter{by: by}
	}
	f.rec.by = by
	return f.rec
}

func (w *recWriter) Set(_ context.Context, s refdata.Set) error {
	w.op, w.set = "set", s
	return w.err
}

func (w *recWriter) Delete(_ context.Context, s refdata.Set) error {
	w.op, w.set = "delete", s
	return w.err
}

func (w *recWriter) Import(_ context.Context, source string, s refdata.Set) (refdata.ImportResult, error) {
	w.op, w.set, w.source = "import", s, source
	return refdata.ImportResult{Generation: 1796170000123456789, Rows: s.Len(), CleanupErr: w.warn}, w.err
}

func (f fakeRef) List(_ context.Context, k refdata.Kind) ([]refdata.Row, error) {
	if f.err != nil {
		return nil, f.err
	}
	at := goldenTime()
	p := func(prefix, site, role, source, by string) refdata.Row {
		return refdata.Row{Source: source, ChangedBy: by, ChangedAt: at,
			Prefix: refdata.Prefix{Prefix: netip.MustParsePrefix(prefix), Site: site, Role: role}}
	}
	switch k {
	case refdata.KindPrefixes:
		// As the store lists them: by key, the winning row first.
		return []refdata.Row{
			p("192.0.2.0/25", "ams1", "infrastructure", "manual", "ops-token"),
			p("192.0.2.0/25", "lon2", "infrastructure", "netbox", "flowctl"),
			p("198.51.100.0/24", "fra1", "customer", "netbox", "flowctl"),
			p("2001:db8:10::/48", "ams1", "customer", "netbox", "flowctl"),
			p("2001:db8:40::/48", "nyc3", "customer", "manual", ""),
		}, nil
	case refdata.KindDevices:
		return []refdata.Row{{Source: "netbox", ChangedBy: "flowctl", ChangedAt: at,
			Device: refdata.Device{Exporter: netip.MustParseAddr("192.0.2.1"), Name: "edge1-ams1", Site: "ams1", Role: "edge"}}}, nil
	}
	return []refdata.Row{{Source: "manual", ChangedBy: "ops-token", ChangedAt: at,
		Interface: refdata.Interface{Exporter: netip.MustParseAddr("192.0.2.1"), IfIndex: 512, Name: "et-0/0/2",
			Description: "transit AS64511", SpeedBps: 100_000_000_000}}}, nil
}

func (f fakeRef) Imports(_ context.Context, limit int) ([]refdata.Import, error) {
	if f.err != nil {
		return nil, f.err
	}
	out := []refdata.Import{
		{Kind: refdata.KindPrefixes, Source: "netbox", Generation: 1796170000123456789, Rows: 1194, FinishedAt: goldenTime(), ChangedBy: "flowctl", Current: true},
		{Kind: refdata.KindPrefixes, Source: "netbox", Generation: 1796168200123456789, Rows: 1190, FinishedAt: goldenTime().Add(-30 * time.Minute), ChangedBy: "flowctl"},
	}
	return out[:min(limit, len(out))], nil
}

func (fakeQuerier) Coverage(_ context.Context, r query.CoverageRequest) (*query.Coverage, error) {
	if r.Hours == 13 {
		return nil, errDatabase
	}
	c := goldenCoverage()
	return &c, nil
}

func goldenCoverage() query.Coverage {
	t0 := goldenTime()
	return query.Coverage{
		From: t0.Add(-23 * time.Hour), To: t0.Add(time.Hour), Bytes: 1700, SrcSiteKnown: 1400, DstSiteKnown: 300,
		ExportersSeen: 2, ExportersNamed: 1, InterfacesSeen: 3, InterfacesNamed: 1,
		UnmatchedFrom: t0.Add(-time.Hour), UnmatchedTo: t0,
		Blocks: []query.Block{{Prefix: netip.MustParsePrefix("203.0.113.0/24"), Bytes: 1400},
			{Prefix: netip.MustParsePrefix("2001:db8:77::/48"), Bytes: 300}},
	}
}

func (fakeQuerier) Values(_ context.Context, r query.ValuesRequest) (*query.Values, error) {
	if r.Q == "fail" {
		return nil, errDatabase
	}
	v := goldenValues()
	return &v, nil
}

func goldenValues() query.Values {
	return query.Values{Source: query.SourceRollup1h, From: goldenTime().Add(-23 * time.Hour), To: goldenTime().Add(time.Hour),
		Values: []query.Value{{Value: "192.0.2.1", Label: "edge1-ams1", Bytes: 3510}, {Value: uint64(64496), Bytes: 3000}}}
}
