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
