package query

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func rows(t *TopN) string {
	var parts []string
	for _, r := range t.Rows {
		parts = append(parts, fmt.Sprintf("%v=%g", r.Key, r.Value))
	}
	if t.Other != nil {
		parts = append(parts, fmt.Sprintf("other=%g", *t.Other))
	}
	return strings.Join(parts, " ") + fmt.Sprintf(" total=%g", t.Total)
}

func TestTopNLive(t *testing.T) {
	l := setupLive(t)
	l.insert(t, testFlows...)
	hours := TimeRange{From: l.base, To: l.base.Add(2 * time.Hour)}
	minutes := TimeRange{From: l.base, To: l.base.Add(90 * time.Minute)}
	for _, c := range []struct {
		name   string
		req    TopNRequest
		source Source
		want   string
	}{
		{"by source AS", TopNRequest{TimeRange: hours, Dimensions: []string{"src_as"}}, SourceRollup1h,
			"[64496]=3000 [64497]=500 [64498]=10 total=3510"},
		{"top 1 and other", TopNRequest{TimeRange: hours, Dimensions: []string{"src_as"}, Limit: 1}, SourceRollup1h,
			"[64496]=3000 other=510 total=3510"},
		{"exactly the keys there are", TopNRequest{TimeRange: hours, Dimensions: []string{"src_as"}, Limit: 3}, SourceRollup1h,
			"[64496]=3000 [64497]=500 [64498]=10 total=3510"},
		{"minute-aligned range", TopNRequest{TimeRange: minutes, Dimensions: []string{"dst_as"}}, SourceRollup1m,
			"[64511]=3500 [64512]=10 total=3510"},
		{"three dimensions", TopNRequest{TimeRange: hours, Dimensions: []string{"src_as", "dst_as", "exporter_ip"}, Limit: 1}, SourceRollup1h,
			"[64496 64511 192.0.2.1]=3000 other=510 total=3510"},
		{"raw dimension", TopNRequest{TimeRange: hours, Dimensions: []string{"dst_addr"}, Limit: 1}, SourceRaw,
			"[203.0.113.1]=3000 other=510 total=3510"},
		{"filtered", TopNRequest{TimeRange: hours, Dimensions: []string{"src_as"}, Filter: ptr(cond("dst_as", OpIn, 64511))}, SourceRollup1h,
			"[64496]=3000 [64497]=500 total=3500"},
		{"flows", TopNRequest{TimeRange: hours, Metric: MetricFlows, Dimensions: []string{"src_as"}}, SourceRollup1h,
			"[64496]=3 [64497]=1 [64498]=1 total=5"},
		{"string dimensions", TopNRequest{TimeRange: hours, Dimensions: []string{"src_site", "flow_type", "exporter_name"}}, SourceRaw,
			"[ ipfix ]=3510 total=3510"},
		{"nothing matches", TopNRequest{TimeRange: hours, Dimensions: []string{"src_as"}, Filter: ptr(cond("src_as", OpIn, 1))}, SourceRollup1h,
			" total=0"},
	} {
		if c.req.Metric == "" {
			c.req.Metric = MetricBytes
		}
		got, err := l.q.TopN(context.Background(), c.req)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
			continue
		}
		if got.Source != c.source {
			t.Errorf("%s: source %s, want %s", c.name, got.Source, c.source)
		}
		if s := rows(got); s != c.want {
			t.Errorf("%s: %s, want %s", c.name, s, c.want)
		}
	}

	// A rate is per second over the whole range.
	got, err := l.q.TopN(context.Background(), TopNRequest{TimeRange: hours, Metric: MetricBPS, Dimensions: []string{"src_as"}, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if want := 3000 * 8 / 7200.0; got.Rows[0].Value != want || got.Total != 3510*8/7200.0 {
		t.Errorf("bps: %s, want %g", rows(got), want)
	}
}

func TestSankeyLive(t *testing.T) {
	l := setupLive(t)
	l.insert(t, testFlows...)
	hours := TimeRange{From: l.base, To: l.base.Add(2 * time.Hour)}
	s, err := l.q.Sankey(context.Background(), SankeyRequest{TimeRange: hours, Metric: MetricBytes,
		Dimensions: []string{"src_as", "dst_as", "exporter_ip"}})
	if err != nil {
		t.Fatal(err)
	}
	var nodes, links []string
	for _, n := range s.Nodes {
		nodes = append(nodes, fmt.Sprintf("%s:%v", n.Dimension, n.Value))
	}
	for _, k := range s.Links {
		links = append(links, fmt.Sprintf("%s>%s=%g", nodes[k.Source], nodes[k.Target], k.Value))
	}
	// Three paths: 64496>64511, 64497>64511, 64498>64512, all through one
	// exporter. dst_as 64511's node is shared, and so is the exporter's.
	if got := strings.Join(nodes, " "); got != "src_as:64496 dst_as:64511 exporter_ip:192.0.2.1 src_as:64497 src_as:64498 dst_as:64512" {
		t.Errorf("nodes: %s", got)
	}
	want := "dst_as:64511>exporter_ip:192.0.2.1=3500 src_as:64496>dst_as:64511=3000 src_as:64497>dst_as:64511=500 " +
		"src_as:64498>dst_as:64512=10 dst_as:64512>exporter_ip:192.0.2.1=10"
	if got := strings.Join(links, " "); got != want {
		t.Errorf("links:\n %s\nwant\n %s", got, want)
	}
	if s.Other != nil || s.Total != 3510 {
		t.Errorf("other %v, total %g", s.Other, s.Total)
	}

	s, err = l.q.Sankey(context.Background(), SankeyRequest{TimeRange: hours, Metric: MetricBytes,
		Dimensions: []string{"dst_site", "flow_type"}})
	if err != nil || len(s.Nodes) != 2 || s.Nodes[1].Value != "ipfix" {
		t.Errorf("string dimensions: %v, nodes %+v", err, s.Nodes)
	}

	s, err = l.q.Sankey(context.Background(), SankeyRequest{TimeRange: hours, Metric: MetricBytes,
		Dimensions: []string{"src_as", "dst_as"}, Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Links) != 1 || s.Links[0].Value != 3000 || s.Other == nil || *s.Other != 510 {
		t.Errorf("limit 1: links %+v, other %v", s.Links, s.Other)
	}
}

func TestWholeRangeRefusals(t *testing.T) {
	q := New(nil, "flows")
	ctx := context.Background()
	for name, err := range map[string]error{
		"topn without dimensions": func() error {
			_, err := q.TopN(ctx, TopNRequest{TimeRange: day, Metric: MetricBytes})
			return err
		}(),
		"topn with four": func() error {
			_, err := q.TopN(ctx, TopNRequest{TimeRange: day, Metric: MetricBytes, Dimensions: []string{"src_as", "dst_as", "proto", "etype"}})
			return err
		}(),
		"topn limit": func() error {
			_, err := q.TopN(ctx, TopNRequest{TimeRange: day, Metric: MetricBytes, Dimensions: []string{"src_as"}, Limit: MaxTopNLimit + 1})
			return err
		}(),
		"sankey with one": func() error {
			_, err := q.Sankey(ctx, SankeyRequest{TimeRange: day, Metric: MetricBytes, Dimensions: []string{"src_as"}})
			return err
		}(),
		"sankey with five": func() error {
			_, err := q.Sankey(ctx, SankeyRequest{TimeRange: day, Metric: MetricBytes, Dimensions: []string{"src_as", "dst_as", "proto", "etype", "in_if"}})
			return err
		}(),
		"sankey over raw for a month": func() error {
			_, err := q.Sankey(ctx, SankeyRequest{TimeRange: TimeRange{From: day.From, To: day.From.Add(30 * 24 * time.Hour)},
				Metric: MetricBytes, Dimensions: []string{"src_addr", "dst_addr"}})
			return err
		}(),
		"timeseries without granularity": func() error {
			_, err := q.Timeseries(ctx, TimeseriesRequest{TimeRange: day, Metric: MetricBytes})
			return err
		}(),
	} {
		if !IsInvalid(err) {
			t.Errorf("%s: %v, want an InvalidError", name, err)
		}
	}
}

// TestWholeRangeRouting: a range on whole hours reads rollup_1h, otherwise
// rollup_1m, and a long one needs no bucket cap.
func TestWholeRangeRouting(t *testing.T) {
	year := TimeRange{From: day.From, To: day.From.Add(365 * 24 * time.Hour)}
	for _, c := range []struct {
		tr   TimeRange
		want Source
	}{
		{day, SourceRollup1h},
		{year, SourceRollup1h},
		{TimeRange{From: day.From.Add(time.Minute), To: day.To}, SourceRollup1m},
		{TimeRange{From: day.From.Add(30 * time.Second), To: day.To}, SourceRollup1h}, // widened to the minute, which is on the hour
	} {
		pl, err := planQuery("flows", c.tr, "", []string{"src_as"}, 1, 3, MetricBytes, nil)
		if err != nil || pl.source != c.want {
			t.Errorf("%s..%s: %v %v, want %s", c.tr.From, c.tr.To, pl.source, err, c.want)
		}
	}
}

// TestSankeyKeepsDimensionsApart: a value in two dimensions is two nodes,
// and links sum over the paths that share them.
func TestSankeyKeepsDimensionsApart(t *testing.T) {
	pl := plan{metric: MetricBytes, from: day.From, to: day.To}
	res := rankedResult{
		keys:     [][]any{{uint64(64496), uint64(64496)}, {uint64(64496), uint64(64511)}, {uint64(64511), uint64(64496)}},
		values:   []uint64{5, 3, 2},
		total:    11,
		distinct: 4,
	}
	s := buildSankey(pl, []string{"src_as", "dst_as"}, res)
	var nodes, links []string
	for _, n := range s.Nodes {
		nodes = append(nodes, fmt.Sprintf("%s:%v", n.Dimension, n.Value))
	}
	for _, k := range s.Links {
		links = append(links, fmt.Sprintf("%d>%d=%g", k.Source, k.Target, k.Value))
	}
	if got := strings.Join(nodes, " "); got != "src_as:64496 dst_as:64496 dst_as:64511 src_as:64511" {
		t.Errorf("nodes: %s", got)
	}
	if got := strings.Join(links, " "); got != "0>1=5 0>2=3 3>1=2" {
		t.Errorf("links: %s", got)
	}
	if s.Other == nil || *s.Other != 1 || s.Total != 11 {
		t.Errorf("other %v, total %g", s.Other, s.Total)
	}
}
