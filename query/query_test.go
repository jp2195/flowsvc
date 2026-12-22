package query

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/chpool"
	"github.com/ClickHouse/ch-go/proto"

	"github.com/jp2195/flowsvc/chtest"
	"github.com/jp2195/flowsvc/deploy/clickhouse"
)

func raws(vals ...any) []json.RawMessage {
	out := make([]json.RawMessage, len(vals))
	for i, v := range vals {
		b, _ := json.Marshal(v)
		out[i] = b
	}
	return out
}

func cond(dim string, op Op, vals ...any) Filter {
	return Filter{Dimension: dim, Op: op, Values: raws(vals...)}
}

var day = TimeRange{
	From: time.Date(2026, 11, 30, 0, 0, 0, 0, time.UTC),
	To:   time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
}

func TestRouting(t *testing.T) {
	week := TimeRange{From: day.From, To: day.From.Add(MaxRawRange)}
	month := TimeRange{From: day.From, To: day.From.Add(30 * 24 * time.Hour)}
	srcPort := cond("src_port", OpIn, 443)
	srcAS := cond("src_as", OpIn, 64496)
	for _, c := range []struct {
		name   string
		tr     TimeRange
		gran   string
		dims   []string
		filter *Filter
		want   Source // "" means refused
	}{
		{"1h, rollup dims", day, "1h", []string{"src_as"}, nil, SourceRollup1h},
		{"1d, rollup dims", month, "1d", []string{"dst_site"}, &srcAS, SourceRollup1h},
		{"5m, rollup dims", day, "5m", []string{"src_as", "dst_as"}, nil, SourceRollup1m},
		{"1m, no dims", day, "1m", nil, nil, SourceRollup1m},
		{"10s", TimeRange{From: day.From, To: day.From.Add(time.Hour)}, "10s", nil, nil, SourceRaw},
		{"raw dimension", day, "1h", []string{"src_port"}, nil, SourceRaw},
		{"raw filter", day, "1h", []string{"src_as"}, &srcPort, SourceRaw},
		{"raw, exactly a week", week, "1h", []string{"dst_addr"}, nil, SourceRaw},
		{"raw, a week between two buckets", TimeRange{From: week.From.Add(7 * time.Second), To: week.To.Add(7 * time.Second)}, "1h", []string{"dst_addr"}, nil, SourceRaw},
		{"raw, a second over a week", TimeRange{From: week.From, To: week.To.Add(time.Second)}, "1h", []string{"dst_addr"}, nil, ""},
		{"raw, over a week", month, "1d", []string{"dst_addr"}, nil, ""},
		{"rollup, a month", month, "1h", []string{"src_as"}, nil, SourceRollup1h},
	} {
		pl, err := planQuery("flows", c.tr, c.gran, c.dims, 0, 2, MetricBytes, c.filter)
		switch {
		case c.want == "" && err == nil:
			t.Errorf("%s: routed to %s, want refused", c.name, pl.source)
		case c.want == "" && !IsInvalid(err):
			t.Errorf("%s: %v, want an InvalidError", c.name, err)
		case c.want != "" && err != nil:
			t.Errorf("%s: %v", c.name, err)
		case c.want != "" && pl.source != c.want:
			t.Errorf("%s: routed to %s, want %s", c.name, pl.source, c.want)
		}
	}
}

func TestAlignment(t *testing.T) {
	tr := TimeRange{From: day.From.Add(90 * time.Second), To: day.From.Add(10*time.Minute + time.Second)}
	pl, err := planQuery("flows", tr, "5m", nil, 0, 2, MetricBytes, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !pl.from.Equal(day.From) || !pl.to.Equal(day.From.Add(15*time.Minute)) {
		t.Errorf("aligned to %s..%s", pl.from, pl.to)
	}
}

func TestPlanRefusals(t *testing.T) {
	big := make([]Filter, maxFilterNodes)
	for i := range big {
		big[i] = cond("src_as", OpIn, i)
	}
	deep := cond("src_as", OpIn, 1)
	for range maxFilterDepth {
		deep = Filter{And: []Filter{deep}}
	}
	manyValues := make([]any, maxConditionValues+1)
	for i := range manyValues {
		manyValues[i] = i
	}
	for name, c := range map[string]struct {
		tr     TimeRange
		gran   string
		dims   []string
		metric Metric
		filter *Filter
	}{
		"unknown granularity": {day, "2m", nil, MetricBytes, nil},
		"empty range":         {TimeRange{From: day.From, To: day.From}, "1m", nil, MetricBytes, nil},
		"reversed range":      {TimeRange{From: day.To, To: day.From}, "1m", nil, MetricBytes, nil},
		"too many buckets":    {TimeRange{From: day.From, To: day.From.Add(30 * 24 * time.Hour)}, "1m", nil, MetricBytes, nil},
		"unknown dimension":   {day, "1m", []string{"src_mac"}, MetricBytes, nil},
		"dimension twice":     {day, "1m", []string{"src_as", "src_as"}, MetricBytes, nil},
		"three dimensions":    {day, "1m", []string{"src_as", "dst_as", "proto"}, MetricBytes, nil},
		"unknown metric":      {day, "1m", nil, "octets", nil},
		"empty node":          {day, "1m", nil, MetricBytes, &Filter{}},
		"two kinds in a node": {day, "1m", nil, MetricBytes, &Filter{And: []Filter{cond("src_as", OpIn, 1)}, Dimension: "src_as"}},
		"empty and":           {day, "1m", nil, MetricBytes, &Filter{And: []Filter{}}},
		"too deep":            {day, "1m", nil, MetricBytes, &deep},
		"too many nodes":      {day, "1m", nil, MetricBytes, &Filter{Or: big}},
		"unknown op":          {day, "1m", nil, MetricBytes, &Filter{Dimension: "src_as", Op: "like", Values: raws(1)}},
		"cidr on an integer":  {day, "1m", nil, MetricBytes, ptr(cond("src_as", OpInCIDR, "10.0.0.0/8"))},
		"no values":           {day, "1m", nil, MetricBytes, ptr(cond("src_as", OpIn))},
		"too many values":     {day, "1m", nil, MetricBytes, ptr(cond("src_as", OpIn, manyValues...))},
		"negative integer":    {day, "1m", nil, MetricBytes, ptr(cond("src_as", OpIn, -1))},
		"fractional integer":  {day, "1m", nil, MetricBytes, ptr(cond("src_as", OpIn, 1.5))},
		"string for integer":  {day, "1m", nil, MetricBytes, ptr(cond("src_as", OpIn, "64496"))},
		"bad address":         {day, "1m", nil, MetricBytes, ptr(cond("src_addr", OpIn, "192.0.2"))},
		"zoned address":       {day, "1m", nil, MetricBytes, ptr(cond("src_addr", OpIn, "fe80::1%eth0"))},
		"bad prefix":          {day, "1m", nil, MetricBytes, ptr(cond("src_addr", OpInCIDR, "192.0.2.1"))},
		"long string":         {day, "1m", nil, MetricBytes, ptr(cond("src_site", OpIn, strings.Repeat("x", maxStringValue+1)))},
	} {
		_, err := planQuery("flows", c.tr, c.gran, c.dims, 0, 2, c.metric, c.filter)
		if !IsInvalid(err) {
			t.Errorf("%s: %v, want an InvalidError", name, err)
		}
	}
}

func ptr[T any](v T) *T { return &v }

// TestNoCallerTextInSQL: whatever a filter says, its values reach ClickHouse
// only as parameters.
func TestNoCallerTextInSQL(t *testing.T) {
	evil := "x') OR 1=1 --"
	f := Filter{Or: []Filter{cond("src_site", OpIn, evil), cond("exporter_name", OpNotIn, evil)}}
	pl, err := planQuery("flows", day, "1m", []string{"src_site"}, 0, 2, MetricBytes, &f)
	if err != nil {
		t.Fatal(err)
	}
	body, params := pl.timeseriesSQL("flows", 10)
	if strings.Contains(body, "OR 1=1") {
		t.Errorf("a caller's value is in the SQL: %s", body)
	}
	if len(params) != 2 {
		t.Errorf("%d parameters, want 2", len(params))
	}
}

func TestPrefixRange(t *testing.T) {
	for _, c := range []struct{ prefix, lo, hi string }{
		{"192.0.2.0/24", "::ffff:192.0.2.0", "::ffff:192.0.2.255"},
		{"192.0.2.77/32", "::ffff:192.0.2.77", "::ffff:192.0.2.77"},
		{"0.0.0.0/0", "::ffff:0.0.0.0", "::ffff:255.255.255.255"},
		{"2001:db8::/32", "2001:db8::", "2001:db8:ffff:ffff:ffff:ffff:ffff:ffff"},
	} {
		v, err := conditionValue(Dimension{Kind: KindIP}, OpInCIDR, raws(c.prefix)[0])
		if err != nil {
			t.Fatal(err)
		}
		if v.lo.String() != c.lo || v.hi.String() != c.hi {
			t.Errorf("%s: %s..%s, want %s..%s", c.prefix, v.lo, v.hi, c.lo, c.hi)
		}
	}
}

// live is a database with the schema applied and a Q over it.
type live struct {
	c    *ch.Client
	db   string
	q    *Q
	base time.Time // an hour boundary inside raw's TTL
}

func setupLive(t *testing.T) *live {
	t.Helper()
	c, db := chtest.Require(t)
	for _, s := range append(clickhouse.Schema(db), clickhouse.Roles(db)...) {
		chtest.Exec(t, c, s)
	}
	o := chtest.Options()
	o.Database = db
	pool, err := chpool.New(context.Background(), chpool.Options{ClientOptions: o, MaxConns: 4})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return &live{c: c, db: db, q: New(pool, db), base: time.Now().UTC().Truncate(time.Hour).Add(-3 * time.Hour)}
}

type flow struct {
	at             time.Duration // after base
	src, dst       string
	srcAS, dstAS   int
	srcPort        int
	bytes, packets int
}

func (l *live) insert(t *testing.T, flows ...flow) {
	t.Helper()
	rows := make([]string, len(flows))
	for i, f := range flows {
		ts := l.base.Add(f.at)
		rows[i] = fmt.Sprintf("(toDateTime64('%s', 9, 'UTC'), toIPv6('192.0.2.1'), 'ipfix', %d, %d, toIPv6('%s'), toIPv6('%s'), %d, 443, 6, 10, 20, %d, %d)",
			ts.Format("2006-01-02 15:04:05.000000000"), f.bytes, f.packets, f.src, f.dst, f.srcPort, f.srcAS, f.dstAS)
	}
	chtest.Exec(t, l.c, "INSERT INTO "+l.db+".ingest (ts, exporter_ip, flow_type, bytes, packets, src_addr, dst_addr, src_port, dst_port, proto, in_if, out_if, src_as, dst_as) VALUES "+strings.Join(rows, ", "))
}

var testFlows = []flow{
	{0, "198.51.100.1", "203.0.113.1", 64496, 64511, 1000, 1000, 10},
	{time.Minute, "198.51.100.1", "203.0.113.1", 64496, 64511, 1000, 1000, 10},
	{61 * time.Minute, "198.51.100.2", "203.0.113.1", 64496, 64511, 2000, 1000, 10},
	{2 * time.Minute, "198.51.100.9", "203.0.113.2", 64497, 64511, 3000, 500, 5},
	{3 * time.Minute, "2001:db8::1", "2001:db8::2", 64498, 64512, 4000, 10, 1},
}

func (l *live) run(t *testing.T, r TimeseriesRequest) *Timeseries {
	t.Helper()
	if r.TimeRange.From.IsZero() {
		r.TimeRange = TimeRange{From: l.base, To: l.base.Add(2 * time.Hour)}
	}
	if r.Metric == "" {
		r.Metric = MetricBytes
	}
	ts, err := l.q.Timeseries(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	return ts
}

func sum(v []float64) float64 {
	s := 0.0
	for _, x := range v {
		s += x
	}
	return s
}

// totals is each series' key and total, in order.
func totals(ts *Timeseries) string {
	var parts []string
	for _, s := range ts.Series {
		k := fmt.Sprint(s.Key)
		if s.Other {
			k = "other"
		}
		parts = append(parts, fmt.Sprintf("%s=%g", k, sum(s.Values)))
	}
	return strings.Join(parts, " ")
}

func TestTimeseriesLive(t *testing.T) {
	l := setupLive(t)
	l.insert(t, testFlows...)

	// testFlows carry 3510 bytes, 36 packets and 5 flows in all.
	for _, c := range []struct {
		name   string
		req    TimeseriesRequest
		source Source
		want   string
	}{
		{"total by minute", TimeseriesRequest{Granularity: "1m"}, SourceRollup1m, "[]=3510"},
		{"total by hour", TimeseriesRequest{Granularity: "1h"}, SourceRollup1h, "[]=3510"},
		{"total by 10s", TimeseriesRequest{Granularity: "10s"}, SourceRaw, "[]=3510"},
		{"by source AS", TimeseriesRequest{Granularity: "1m", Dimensions: []string{"src_as"}}, SourceRollup1m,
			"[64496]=3000 [64497]=500 [64498]=10"},
		{"top 2 and other", TimeseriesRequest{Granularity: "1h", Dimensions: []string{"src_as"}, Limit: 2}, SourceRollup1h,
			"[64496]=3000 [64497]=500 other=10"},
		{"two dimensions", TimeseriesRequest{Granularity: "1h", Dimensions: []string{"src_as", "dst_as"}, Limit: 1}, SourceRollup1h,
			"[64496 64511]=3000 other=510"},
		{"by address, from raw", TimeseriesRequest{Granularity: "1h", Dimensions: []string{"src_addr"}}, SourceRaw,
			"[198.51.100.1]=2000 [198.51.100.2]=1000 [198.51.100.9]=500 [2001:db8::1]=10"},
		{"by port, from raw", TimeseriesRequest{Granularity: "1m", Dimensions: []string{"src_port"}}, SourceRaw,
			"[1000]=2000 [2000]=1000 [3000]=500 [4000]=10"},
		{"filter by AS", TimeseriesRequest{Granularity: "1m", Filter: ptr(cond("src_as", OpIn, 64497))}, SourceRollup1m, "[]=500"},
		{"filter excluding ASes", TimeseriesRequest{Granularity: "1m", Filter: ptr(cond("src_as", OpNotIn, 64496, 64497))}, SourceRollup1m, "[]=10"},
		{"filter by IPv4 prefix", TimeseriesRequest{Granularity: "1m", Filter: ptr(cond("src_addr", OpInCIDR, "198.51.100.0/30"))}, SourceRaw, "[]=3000"},
		{"filter by IPv6 prefix", TimeseriesRequest{Granularity: "1m", Filter: ptr(cond("src_addr", OpInCIDR, "2001:db8::/32"))}, SourceRaw, "[]=10"},
		{"filter outside a prefix", TimeseriesRequest{Granularity: "1m", Filter: ptr(cond("dst_addr", OpNotInCIDR, "203.0.113.0/24"))}, SourceRaw, "[]=10"},
		{"filter by address", TimeseriesRequest{Granularity: "1m", Filter: ptr(cond("dst_addr", OpIn, "203.0.113.2"))}, SourceRaw, "[]=500"},
		{"or of conditions", TimeseriesRequest{Granularity: "1m", Filter: &Filter{Or: []Filter{
			cond("src_as", OpIn, 64497), cond("dst_as", OpIn, 64512)}}}, SourceRollup1m, "[]=510"},
		{"and of conditions", TimeseriesRequest{Granularity: "1m", Filter: &Filter{And: []Filter{
			cond("src_as", OpIn, 64496), cond("src_port", OpIn, 2000)}}}, SourceRaw, "[]=1000"},
		{"by site, from the rollup", TimeseriesRequest{Granularity: "1m", Dimensions: []string{"src_site"}}, SourceRollup1m, "[]=3510"},
		{"by flow type, from raw", TimeseriesRequest{Granularity: "1m", Dimensions: []string{"flow_type", "src_role"}}, SourceRaw, "[ipfix ]=3510"},
		{"flows", TimeseriesRequest{Granularity: "1m", Metric: MetricFlows}, SourceRollup1m, "[]=5"},
		{"flows from raw", TimeseriesRequest{Granularity: "10s", Metric: MetricFlows}, SourceRaw, "[]=5"},
		{"packets", TimeseriesRequest{Granularity: "1h", Metric: MetricPackets}, SourceRollup1h, "[]=36"},
	} {
		ts := l.run(t, c.req)
		if ts.Source != c.source {
			t.Errorf("%s: source %s, want %s", c.name, ts.Source, c.source)
		}
		if got := totals(ts); got != c.want {
			t.Errorf("%s: %s, want %s", c.name, got, c.want)
		}
	}
}

// TestTimeseriesBuckets: values land in the right buckets, the series are
// dense, and rates divide by the bucket's length.
func TestTimeseriesBuckets(t *testing.T) {
	l := setupLive(t)
	l.insert(t, testFlows...)
	ts := l.run(t, TimeseriesRequest{Granularity: "1m", Metric: MetricBPS})
	if len(ts.Timestamps) != 120 || len(ts.Series) != 1 || len(ts.Series[0].Values) != 120 {
		t.Fatalf("%d timestamps, %d series", len(ts.Timestamps), len(ts.Series))
	}
	if !ts.Timestamps[0].Equal(l.base) || !ts.Timestamps[61].Equal(l.base.Add(61*time.Minute)) {
		t.Errorf("timestamps start %s, [61] %s", ts.Timestamps[0], ts.Timestamps[61])
	}
	v := ts.Series[0].Values
	for i, want := range map[int]float64{0: 1000 * 8 / 60.0, 1: 1000 * 8 / 60.0, 2: 500 * 8 / 60.0, 3: 10 * 8 / 60.0, 61: 1000 * 8 / 60.0, 4: 0, 119: 0} {
		if diff := v[i] - want; diff > 1e-9 || diff < -1e-9 {
			t.Errorf("bps[%d] = %g, want %g", i, v[i], want)
		}
	}
}

// TestNoDataIsEmptySeries: a range with no flows answers empty, not null.
func TestNoDataIsEmptySeries(t *testing.T) {
	l := setupLive(t)
	ts := l.run(t, TimeseriesRequest{Granularity: "1m", Dimensions: []string{"src_as"}})
	if ts.Series == nil || len(ts.Series) != 0 || len(ts.Timestamps) != 120 {
		t.Errorf("series %v, %d timestamps", ts.Series, len(ts.Timestamps))
	}
}

// TestStringParametersRoundTrip: a string value arrives in ClickHouse
// exactly as sent, whatever it holds.
func TestStringParametersRoundTrip(t *testing.T) {
	c, _ := chtest.Require(t)
	for _, s := range []string{
		"plain", "", "it's", `back\slash`, `\'`, `\\'`, "new\nline", "tab\there", "nul\x00byte",
		"{p0:String}", "x') OR 1=1 --", "ünïcödé ✓", `'\n'`, `\N`,
	} {
		var p params
		holder := p.add("String", s)
		var got proto.ColStr
		err := c.Do(context.Background(), ch.Query{
			Body: "SELECT " + holder + " AS v", Parameters: p.list,
			Result: proto.Results{{Name: "v", Data: &got}},
		})
		if err != nil {
			t.Errorf("%q: %v", s, err)
			continue
		}
		if got.Rows() != 1 || got.Row(0) != s {
			t.Errorf("sent %q, ClickHouse saw %q", s, got.Row(0))
		}
	}
}
