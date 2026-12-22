package query

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/proto"
)

// TopNRequest ranks dimension keys by a metric over a whole time range.
type TopNRequest struct {
	TimeRange  TimeRange `json:"time_range"`
	Metric     Metric    `json:"metric"`
	Dimensions []string  `json:"dimensions,omitempty"`
	Filter     *Filter   `json:"filter,omitempty"`
	// Limit is how many keys to return. 0 means DefaultTopNLimit.
	Limit int `json:"limit,omitempty"`
}

// Top-N limits.
const (
	DefaultTopNLimit = 10
	MaxTopNLimit     = 1000
	maxTopNDims      = 3
)

// TopN is a TopNRequest's answer.
type TopN struct {
	Source   Source
	From, To time.Time
	// Complete is the part of From..To whose flows are all stored.
	Complete   TimeRange
	Metric     Metric
	Dimensions []string
	// Rows are the top keys, largest first.
	Rows []Row
	// Other is the metric over every key outside Rows; nil when there are
	// none.
	Other *float64
	// Total is the metric over every matching flow.
	Total float64
}

// Row is one key and its value.
type Row struct {
	// Key holds one value per dimension, as Series.Key does.
	Key   []any
	Value float64
}

// TopN runs r.
func (q *Q) TopN(ctx context.Context, r TopNRequest) (*TopN, error) {
	pl, err := planQuery(q.db, r.TimeRange, "", r.Dimensions, 1, maxTopNDims, r.Metric, r.Filter)
	if err != nil {
		return nil, err
	}
	limit, err := checkLimit(r.Limit, DefaultTopNLimit, MaxTopNLimit)
	if err != nil {
		return nil, err
	}
	complete, err := q.complete(ctx, pl)
	if err != nil {
		return nil, fmt.Errorf("query: topn: %w", err)
	}
	res, err := q.ranked(ctx, pl, limit)
	if err != nil {
		return nil, fmt.Errorf("query: topn: %w", err)
	}
	out := &TopN{Source: pl.source, From: pl.from, To: pl.to, Complete: complete, Metric: pl.metric,
		Dimensions: slices.Clone(r.Dimensions), Rows: make([]Row, len(res.keys)), Total: pl.scale(res.total)}
	inRows := uint64(0)
	for i := range res.keys {
		out.Rows[i] = Row{Key: res.keys[i], Value: pl.scale(res.values[i])}
		inRows += res.values[i]
	}
	if res.distinct > uint64(len(res.keys)) {
		other := pl.scale(res.total - inRows)
		out.Other = &other
	}
	return out, nil
}

func checkLimit(limit, def, max int) (int, error) {
	if limit == 0 {
		return def, nil
	}
	if limit < 1 || limit > max {
		return 0, invalid("limit: 1 to %d", max)
	}
	return limit, nil
}

// scale turns a sum over the plan's range into the metric's value: as it
// is for counts, per second over the whole range for rates.
func (pl plan) scale(v uint64) float64 {
	isRate, factor := pl.metric.rate()
	if !isRate {
		return float64(v)
	}
	return float64(v) * factor / pl.to.Sub(pl.from).Seconds()
}

// rankedResult is the top keys of a plan's dimensions, with the total and
// the number of distinct keys over every matching flow.
type rankedResult struct {
	keys     [][]any
	values   []uint64
	total    uint64
	distinct uint64
}

// ranked runs the top-limit query for pl. The window functions run after
// GROUP BY and before LIMIT, so total and distinct count every key, not
// only the ones returned.
func (q *Q) ranked(ctx context.Context, pl plan, limit int) (rankedResult, error) {
	var p params
	where := pl.where(&p)
	exprs := make([]string, len(pl.dims))
	keys := make([]string, len(pl.dims))
	for i, d := range pl.dims {
		keys[i] = "k" + strconv.Itoa(i)
		exprs[i] = d.expr() + " AS " + keys[i]
	}
	body := fmt.Sprintf("SELECT %s, %s AS v, sum(v) OVER () AS total, count() OVER () AS distinct_keys "+
		"FROM %s.%s WHERE %s GROUP BY %s ORDER BY v DESC, %s LIMIT %d",
		strings.Join(exprs, ", "), pl.metric.sum(pl.source), q.db, pl.source, where,
		strings.Join(keys, ", "), strings.Join(keys, ", "), limit)

	cols := newKeyColumns(pl.dims)
	var v, total, distinct proto.ColUInt64
	results := proto.Results{}
	for i := range pl.dims {
		results = append(results, proto.ResultColumn{Name: keys[i], Data: cols[i]})
	}
	results = append(results, proto.ResultColumn{Name: "v", Data: &v},
		proto.ResultColumn{Name: "total", Data: &total}, proto.ResultColumn{Name: "distinct_keys", Data: &distinct})
	var out rankedResult
	err := q.rows(ctx, ch.Query{Body: body, Parameters: p.list}, results, func(row int) {
		key := make([]any, len(pl.dims))
		for i := range pl.dims {
			key[i] = cols.value(i, row)
		}
		out.keys = append(out.keys, key)
		out.values = append(out.values, v.Row(row))
		out.total, out.distinct = total.Row(row), distinct.Row(row)
	})
	if err != nil {
		return rankedResult{}, err
	}
	return out, nil
}
