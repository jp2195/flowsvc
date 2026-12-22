package query

import (
	"context"
	"fmt"
	"slices"
	"time"
)

// SankeyRequest asks how traffic flows through two to four dimensions: the
// top paths (one value per dimension, in order) by a metric over a time
// range.
type SankeyRequest struct {
	TimeRange  TimeRange `json:"time_range"`
	Metric     Metric    `json:"metric"`
	Dimensions []string  `json:"dimensions,omitempty"`
	Filter     *Filter   `json:"filter,omitempty"`
	// Limit is how many paths to draw. 0 means DefaultSankeyLimit.
	Limit int `json:"limit,omitempty"`
}

// Sankey limits.
const (
	DefaultSankeyLimit = 50
	MaxSankeyLimit     = 500
	minSankeyDims      = 2
	maxSankeyDims      = 4
)

// Sankey is a SankeyRequest's answer: the top paths drawn as nodes, one per
// dimension and value, and links between consecutive dimensions.
type Sankey struct {
	Source   Source
	From, To time.Time
	// Complete is the part of From..To whose flows are all stored.
	Complete   TimeRange
	Metric     Metric
	Dimensions []string
	Nodes      []Node
	// Links are summed over the paths they belong to, largest first.
	Links []Link
	// Other is the metric over every path outside the top Limit; nil when
	// there are none.
	Other *float64
	Total float64
}

// Node is one value of one dimension. The same value in two dimensions is
// two nodes.
type Node struct {
	Dimension string
	Value     any
}

// Link joins two nodes (indexes into Nodes) of consecutive dimensions.
type Link struct {
	Source, Target int
	Value          float64
}

// Sankey runs r.
func (q *Q) Sankey(ctx context.Context, r SankeyRequest) (*Sankey, error) {
	pl, err := planQuery(q.db, r.TimeRange, "", r.Dimensions, minSankeyDims, maxSankeyDims, r.Metric, r.Filter)
	if err != nil {
		return nil, err
	}
	limit, err := checkLimit(r.Limit, DefaultSankeyLimit, MaxSankeyLimit)
	if err != nil {
		return nil, err
	}
	complete, err := q.complete(ctx, pl)
	if err != nil {
		return nil, fmt.Errorf("query: sankey: %w", err)
	}
	res, err := q.ranked(ctx, pl, limit)
	if err != nil {
		return nil, fmt.Errorf("query: sankey: %w", err)
	}
	out := buildSankey(pl, r.Dimensions, res)
	out.Complete = complete
	return out, nil
}

func buildSankey(pl plan, dims []string, res rankedResult) *Sankey {
	out := &Sankey{Source: pl.source, From: pl.from, To: pl.to, Metric: pl.metric,
		Dimensions: slices.Clone(dims), Nodes: []Node{}, Links: []Link{}, Total: pl.scale(res.total)}
	type nodeKey struct {
		dim   int
		value any
	}
	nodeIndex := map[nodeKey]int{}
	node := func(dim int, value any) int {
		k := nodeKey{dim, value}
		if i, ok := nodeIndex[k]; ok {
			return i
		}
		nodeIndex[k] = len(out.Nodes)
		out.Nodes = append(out.Nodes, Node{Dimension: dims[dim], Value: value})
		return nodeIndex[k]
	}
	type linkKey struct{ from, to int }
	sums := map[linkKey]uint64{}
	var order []linkKey
	inPaths := uint64(0)
	for i, key := range res.keys {
		inPaths += res.values[i]
		for d := 0; d+1 < len(key); d++ {
			lk := linkKey{node(d, key[d]), node(d+1, key[d+1])}
			if _, ok := sums[lk]; !ok {
				order = append(order, lk)
			}
			sums[lk] += res.values[i]
		}
	}
	for _, lk := range order {
		out.Links = append(out.Links, Link{Source: lk.from, Target: lk.to, Value: pl.scale(sums[lk])})
	}
	slices.SortStableFunc(out.Links, func(a, b Link) int {
		switch {
		case a.Value > b.Value:
			return -1
		case a.Value < b.Value:
			return 1
		}
		return 0
	})
	if res.distinct > uint64(len(res.keys)) {
		other := pl.scale(res.total - inPaths)
		out.Other = &other
	}
	return out
}
