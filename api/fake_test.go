package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/jp2195/flowsvc/query"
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
