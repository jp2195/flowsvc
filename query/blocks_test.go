package query

import (
	"context"
	"fmt"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/chpool"
	"github.com/ClickHouse/ch-go/proto"
	"github.com/jp2195/flowsvc/chtest"
)

// TestManyBlocksLive: every query reads a result ClickHouse sends in
// several blocks whole, and answers as it does from one block. ch-go
// decodes each block into the same columns, over the one before, and fails
// a query that gets a second block it was not told how to read.
func TestManyBlocksLive(t *testing.T) {
	l := setupLive(t)
	// A part each, kept apart: rows read straight from raw, as flow search
	// reads them, come a part to a block at the least.
	chtest.Exec(t, l.c, "SYSTEM STOP MERGES "+l.db+".raw")
	for _, f := range testFlows {
		l.insert(t, f)
	}
	now := time.Now().UTC()
	var rows []string
	for i := range 6 {
		rows = append(rows, fmt.Sprintf("(toDateTime64('%s', 9, 'UTC'), toIPv6('192.0.2.%d'), '%s', %d, %d, 1, %d, %d, toIPv6('198.51.%d.1'), toIPv6('203.0.%d.1'))",
			now.Add(-time.Duration(i+1)*time.Minute).Format("2006-01-02 15:04:05.000000000"), 1+i%3, []string{"ipfix", "netflow_v9"}[i%2],
			100*(i+1), 1000*(i+1), 10+i, 20+i, i, i))
	}
	chtest.Exec(t, l.c, "INSERT INTO "+l.db+".ingest (ts, exporter_ip, flow_type, sampling_rate, bytes, packets, in_if, out_if, src_addr, dst_addr) VALUES "+
		strings.Join(rows, ", "))

	// A server that sends a block for every row.
	o := chtest.Options()
	o.Database = l.db
	o.Settings = []ch.Setting{{Key: "max_block_size", Value: "1"}}
	pool, err := chpool.New(context.Background(), chpool.Options{ClientOptions: o, MaxConns: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	blocks := 0
	var n proto.ColUInt64
	if err := pool.Do(context.Background(), ch.Query{Body: "SELECT number FROM numbers(3)", Result: proto.Results{{Name: "number", Data: &n}},
		OnResult: func(_ context.Context, b proto.Block) error {
			if b.Rows > 0 {
				blocks++
			}
			return nil
		}}); err != nil {
		t.Fatal(err)
	}
	if blocks < 2 {
		t.Fatalf("max_block_size=1 sent %d blocks for 3 rows; the test needs several", blocks)
	}
	small := New(pool, l.db)

	ctx := context.Background()
	hours := TimeRange{From: l.base, To: l.base.Add(2 * time.Hour)}
	exporter := netip.MustParseAddr("192.0.2.1")
	// page is what a page of flows shows: its flows' times, newest first,
	// and whether more follow.
	type page struct {
		Times []time.Time
		More  bool
	}
	cases := []struct {
		name string
		run  func(q *Q) (any, error)
		// want, when set, is the answer; else it is the default server's.
		// Rows straight from raw come a part to a block whatever the
		// settings, so flow search has no one-block answer to compare.
		want any
	}{
		{"timeseries", func(q *Q) (any, error) {
			return q.Timeseries(ctx, TimeseriesRequest{TimeRange: hours, Granularity: "1m", Metric: MetricBytes, Dimensions: []string{"src_addr"}})
		}, nil},
		{"top-N", func(q *Q) (any, error) {
			return q.TopN(ctx, TopNRequest{TimeRange: hours, Metric: MetricBytes, Dimensions: []string{"src_as", "dst_addr"}})
		}, nil},
		{"sankey", func(q *Q) (any, error) {
			return q.Sankey(ctx, SankeyRequest{TimeRange: hours, Metric: MetricBytes, Dimensions: []string{"src_as", "dst_as"}})
		}, nil},
		{"flows", func(q *Q) (any, error) {
			f, err := q.Flows(ctx, FlowsRequest{TimeRange: hours, Limit: 3})
			if err != nil {
				return nil, err
			}
			p := page{More: f.NextCursor != ""}
			for _, fl := range f.Flows {
				p.Times = append(p.Times, fl.Time)
			}
			return p, nil
		}, page{Times: []time.Time{l.base.Add(61 * time.Minute), l.base.Add(3 * time.Minute), l.base.Add(2 * time.Minute)}, More: true}},
		{"values", func(q *Q) (any, error) {
			v, err := q.Values(ctx, ValuesRequest{Dimension: "src_as"})
			if err != nil {
				return nil, err
			}
			return v.Values, nil
		}, nil},
		{"coverage", func(q *Q) (any, error) {
			c, err := q.Coverage(ctx, CoverageRequest{})
			if err != nil {
				return nil, err
			}
			return c.Blocks, nil
		}, nil},
		{"exporters", func(q *Q) (any, error) {
			e, err := q.Exporters(ctx, ExportersRequest{})
			if err != nil {
				return nil, err
			}
			for i := range e.Exporters {
				// Rates are over the window to now, which moves.
				e.Exporters[i].FlowsPerSecond, e.Exporters[i].BytesPerSecond = 0, 0
			}
			return e.Exporters, nil
		}, nil},
		{"interfaces", func(q *Q) (any, error) {
			in, err := q.ExporterInterfaces(ctx, InterfacesRequest{Exporter: exporter})
			if err != nil {
				return nil, err
			}
			for i := range in.Interfaces {
				in.Interfaces[i].InBps, in.Interfaces[i].OutBps = 0, 0
			}
			return in.Interfaces, nil
		}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			want := c.want
			if want == nil {
				var err error
				if want, err = c.run(l.q); err != nil {
					t.Fatalf("default server: %v", err)
				}
			}
			for name, q := range map[string]*Q{"default server": l.q, "a block a row": small} {
				got, err := c.run(q)
				if err != nil {
					t.Fatalf("%s: %v", name, err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s:\n%+v\nwant\n%+v", name, got, want)
				}
			}
			if v := reflect.Indirect(reflect.ValueOf(want)); v.Kind() == reflect.Slice && v.Len() < 2 {
				t.Errorf("%d rows; the test needs several to cross blocks", v.Len())
			}
		})
	}
}
