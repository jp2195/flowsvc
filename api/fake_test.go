package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jp2195/flowsvc/exports"
	"github.com/jp2195/flowsvc/query"
	"github.com/jp2195/flowsvc/refdata"
	"github.com/jp2195/flowsvc/savedqueries"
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
		Complete: query.TimeRange{From: t0, To: t0.Add(7 * time.Minute)},
		Metric:   query.MetricBPS, Dimensions: []string{"src_as", "exporter_ip"},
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
		Complete: query.TimeRange{From: t0, To: t0},
		Metric:   query.MetricFlows, Dimensions: []string{},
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
		Source: query.SourceRollup1h, From: goldenTime(), To: goldenTime().Add(time.Hour),
		Complete: query.TimeRange{From: goldenTime().Add(time.Minute), To: goldenTime().Add(time.Hour)}, Metric: query.MetricBytes,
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
		Complete:   query.TimeRange{From: goldenTime(), To: goldenTime().Add(time.Hour)},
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

// The exporter fakes answer from goldens; 198.51.100.77 has sent nothing.
var unseenExporter = netip.MustParseAddr("198.51.100.77")

func (fakeQuerier) Exporters(_ context.Context, r query.ExportersRequest) (*query.Exporters, error) {
	ex := goldenExporters()
	return &ex, nil
}

func (fakeQuerier) Exporter(_ context.Context, r query.ExporterRequest) (*query.ExporterDetail, error) {
	if r.Exporter == unseenExporter {
		return nil, query.ErrNotFound
	}
	d := goldenExporterDetail()
	return &d, nil
}

func (fakeQuerier) ExporterInterfaces(_ context.Context, r query.InterfacesRequest) (*query.Interfaces, error) {
	if r.Exporter == unseenExporter {
		return nil, query.ErrNotFound
	}
	ifs := goldenInterfaces()
	return &ifs, nil
}

// goldenExporters has one exporter in each state, given the collector
// view goldenCollectorView: missing templates, silent, no sampling rate
// and sending.
func goldenExporters() query.Exporters {
	now := goldenTime()
	from, to := now.Add(-time.Hour+30*time.Second), now.Add(30*time.Second)
	return query.Exporters{From: from, To: to, Now: now, RecentFrom: now.Add(-query.RecentWindow),
		Exporters: []query.ExporterTraffic{
			{IP: netip.MustParseAddr("192.0.2.1"), Name: "edge1-ams1", Site: "ams1", FlowTypes: []string{"ipfix"},
				SamplingRates: []uint64{1000}, FlowsPerSecond: 18200.5, BytesPerSecond: 2.5e9, LastSeen: now.Add(-time.Second + 123), Recent: true},
			{IP: netip.MustParseAddr("192.0.2.34"), Name: "edge2-lon2", Site: "lon2", FlowTypes: []string{}, SamplingRates: []uint64{},
				FlowsPerSecond: 3.2, BytesPerSecond: 4000, LastSeen: now.Add(-14 * time.Minute).Truncate(time.Minute)},
			{IP: netip.MustParseAddr("192.0.2.97"), FlowTypes: []string{"ipfix", "netflow_v9"}, SamplingRates: []uint64{0, 512},
				FlowsPerSecond: 3100, BytesPerSecond: 1e6, LastSeen: now.Add(-2 * time.Second), Recent: true},
			{IP: netip.MustParseAddr("2001:db8:3::1"), Name: "tor-a12-ams1", Site: "ams1", FlowTypes: []string{"sflow_v5"},
				SamplingRates: []uint64{4096}, FlowsPerSecond: 6300, BytesPerSecond: 9e8, LastSeen: now.Add(-time.Second), Recent: true},
		}}
}

// goldenCollectorView is one collector's report: 192.0.2.1 missing a
// template a minute ago, the sFlow exporter with none to miss, and nothing
// of the others.
func goldenCollectorView() collectorView {
	now := goldenTime()
	miss := now.Add(-time.Minute)
	return collectorView{configured: 2, answered: 1, exporters: map[netip.Addr]collectorExporter{
		netip.MustParseAddr("192.0.2.1"): {CollectorID: "edge-1", LastDatagram: now.Add(-time.Second), Templates: 6,
			DecodeErrors: 2, TemplateMisses: 1203, LastTemplateMiss: &miss},
		netip.MustParseAddr("2001:db8:3::1"): {CollectorID: "edge-1", LastDatagram: now, Templates: 0},
	}}
}

func goldenExporterDetail() query.ExporterDetail {
	ex := goldenExporters()
	t0 := ex.From.Truncate(time.Minute)
	d := query.ExporterDetail{Exporters: ex, Exporter: ex.Exporters[0], Granularity: "1m"}
	d.Exporters.Exporters = nil
	for i := range 3 {
		d.Timestamps = append(d.Timestamps, t0.Add(time.Duration(i)*time.Minute))
		d.FlowsPerSecond = append(d.FlowsPerSecond, 18000+float64(i))
	}
	return d
}

func goldenInterfaces() query.Interfaces {
	now := goldenTime()
	return query.Interfaces{Exporter: netip.MustParseAddr("192.0.2.1"), From: now.Add(-time.Hour + 30*time.Second),
		To: now.Add(30 * time.Second), Now: now,
		Interfaces: []query.Interface{
			{IfIndex: 512, Name: "et-0/0/2", Description: "transit AS64511", SpeedBps: 100_000_000_000,
				InBps: 71.2e9, OutBps: 33e9, InP95: 84e9, OutP95: 41e9},
			{IfIndex: 517, InBps: 0.42e9, OutBps: 0.11e9, InP95: 0.5e9, OutP95: 0},
		}}
}

// Exports.

func (fakeQuerier) Export(_ context.Context, r query.ExportRequest) (*query.ExportResult, error) {
	return &query.ExportResult{Rows: 1212, Bytes: 34567}, nil
}

// exampleExportID is the job fakeJobs holds for the default tenant from
// the start, so GET /v1/exports/{id} has one to answer.
const exampleExportID = "0123456789abcdef0123456789abcdef"

// fakeJobs is an in-memory export_jobs: the newest put of each job wins.
type fakeJobs struct {
	mu   sync.Mutex
	jobs map[string]exports.Job // by tenant and id
	err  error
	puts []exports.Job
}

func newFakeJobs() *fakeJobs {
	j := goldenExport(exports.Done)
	return &fakeJobs{jobs: map[string]exports.Job{DefaultTenant + "/" + j.ID: j}}
}

func (f *fakeJobs) Put(_ context.Context, j exports.Job) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.puts = append(f.puts, j)
	if old, ok := f.jobs[j.Tenant+"/"+j.ID]; !ok || j.UpdatedAt.After(old.UpdatedAt) {
		f.jobs[j.Tenant+"/"+j.ID] = j
	}
	return nil
}

func (f *fakeJobs) Get(_ context.Context, tenant, id string) (*exports.Job, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	j, ok := f.jobs[tenant+"/"+id]
	if !ok {
		return nil, nil
	}
	return &j, nil
}

func (f *fakeJobs) List(_ context.Context, tenant string, limit int) ([]exports.Job, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	var out []exports.Job
	for _, j := range f.jobs {
		if j.Tenant == tenant {
			out = append(out, j)
		}
	}
	slices.SortFunc(out, func(a, b exports.Job) int { return b.CreatedAt.Compare(a.CreatedAt) })
	return out[:min(limit, len(out))], nil
}

// get returns the newest state of tenant's job id.
func (f *fakeJobs) get(tenant, id string) exports.Job {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.jobs[tenant+"/"+id]
}

// goldenExport is the example job in state st.
func goldenExport(st exports.State) exports.Job {
	t0 := goldenTime()
	j := exports.Job{Tenant: DefaultTenant, ID: exampleExportID, CreatedBy: "ops", State: st, Format: query.ExportParquet,
		From: t0.Add(-time.Hour), To: t0.Add(123456789), Filter: `{"dimension":"dst_port","op":"in","values":[443]}`,
		ObjectKey: "default/2026-11-30/" + exampleExportID + ".parquet", CreatedAt: t0, Deadline: t0.Add(10 * time.Minute), UpdatedAt: t0}
	switch st {
	case exports.Running:
		j.StartedAt = t0.Add(time.Second)
	case exports.Done:
		j.StartedAt, j.FinishedAt, j.Rows, j.Bytes = t0.Add(time.Second), t0.Add(time.Minute), 1212, 34567
	case exports.Failed:
		j.StartedAt, j.FinishedAt, j.Error = t0.Add(time.Second), t0.Add(time.Minute), "the export exceeded this tenant's memory limit; narrow its time range or filter"
	}
	return j
}

// testExports is an export setup over jobs.
func testExports(jobs *fakeJobs) ExportOptions {
	return ExportOptions{Jobs: jobs, Collection: "flowsvc_exports"}
}

// goldenSavedQuery is the saved query fakeSaved holds for the default
// tenant, under exampleExportID, the id every {id} example uses.
func goldenSavedQuery() savedqueries.Query {
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	return savedqueries.Query{
		Tenant: DefaultTenant, ID: exampleExportID, Name: "Web traffic, ams1 to fra1",
		Link:      "/flows/explore?q=eyJ3aW5kb3ciOiIyNGgiLCJtZXRyaWMiOiJicHMifQ&view=top",
		CreatedBy: "test", CreatedAt: t0, UpdatedBy: "test", UpdatedAt: t0.Add(time.Minute),
	}
}

// fakeSaved is an in-memory saved_queries: the newest put of each query
// wins, and one whose newest put deletes it is gone.
type fakeSaved struct {
	mu      sync.Mutex
	queries map[string]savedqueries.Query
	err     error
	puts    []savedqueries.Query
	// sticky keeps goldenSavedQuery whatever is put, so contract tests that
	// run its operations in any order all find it.
	sticky bool
}

func newFakeSaved() *fakeSaved {
	q := goldenSavedQuery()
	return &fakeSaved{queries: map[string]savedqueries.Query{q.Tenant + "/" + q.ID: q}}
}

func (f *fakeSaved) Put(_ context.Context, q savedqueries.Query) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.puts = append(f.puts, q)
	if f.sticky && q.ID == exampleExportID {
		return nil
	}
	if old, ok := f.queries[q.Tenant+"/"+q.ID]; !ok || q.UpdatedAt.After(old.UpdatedAt) {
		f.queries[q.Tenant+"/"+q.ID] = q
	}
	return nil
}

func (f *fakeSaved) Get(_ context.Context, tenant, id string) (*savedqueries.Query, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	q, ok := f.queries[tenant+"/"+id]
	if !ok || q.Deleted {
		return nil, nil
	}
	return &q, nil
}

func (f *fakeSaved) List(_ context.Context, tenant string, limit int) ([]savedqueries.Query, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return nil, f.err
	}
	var out []savedqueries.Query
	for _, q := range f.queries {
		if q.Tenant == tenant && !q.Deleted {
			out = append(out, q)
		}
	}
	slices.SortFunc(out, func(a, b savedqueries.Query) int {
		return cmp.Or(cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), cmp.Compare(a.ID, b.ID))
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}
