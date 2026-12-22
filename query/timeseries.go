package query

import (
	"context"
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/proto"
)

// TimeseriesRequest is a metric over time, split by up to two dimensions.
type TimeseriesRequest struct {
	TimeRange   TimeRange `json:"time_range"`
	Granularity string    `json:"granularity"`
	Metric      Metric    `json:"metric"`
	Dimensions  []string  `json:"dimensions,omitempty"`
	Filter      *Filter   `json:"filter,omitempty"`
	// Limit is how many series to return, ranked by the metric's total;
	// the rest are summed into one "other" series. 0 means DefaultLimit.
	Limit int `json:"limit,omitempty"`
}

// Series limits for a timeseries.
const (
	DefaultLimit      = 10
	MaxLimit          = 50
	maxTimeseriesDims = 2
)

// Timeseries is a TimeseriesRequest's answer: dense series on shared
// timestamps.
type Timeseries struct {
	Source      Source
	Granularity string
	From, To    time.Time
	// Complete is the part of From..To whose flows are all stored.
	Complete   TimeRange
	Metric     Metric
	Dimensions []string
	// Timestamps are the buckets' starts, From to To by Granularity.
	Timestamps []time.Time
	// Series are ranked by total, largest first, with Other last.
	Series []Series
}

// Series is one dimension key's values, one per timestamp.
type Series struct {
	// Key holds one value per dimension: uint64 for integers, string for
	// strings and addresses. Nil for the "other" series.
	Key    []any
	Other  bool
	Values []float64
	total  float64
}

// Timeseries runs r.
func (q *Q) Timeseries(ctx context.Context, r TimeseriesRequest) (*Timeseries, error) {
	return q.timeseries(ctx, r, false)
}

// timeseries is Timeseries, or with everyRecord one that counts every flow
// record received, for an exporter's own rate of them.
func (q *Q) timeseries(ctx context.Context, r TimeseriesRequest, everyRecord bool) (*Timeseries, error) {
	if r.Granularity == "" {
		return nil, invalid("granularity: required")
	}
	pl, err := planQuery(q.db, r.TimeRange, r.Granularity, r.Dimensions, 0, maxTimeseriesDims, r.Metric, r.Filter)
	if err != nil {
		return nil, err
	}
	pl.everyRecord = everyRecord
	limit := r.Limit
	if limit == 0 {
		limit = DefaultLimit
	}
	if limit < 1 || limit > MaxLimit {
		return nil, invalid("limit: 1 to %d", MaxLimit)
	}
	body, params := pl.timeseriesSQL(q.db, limit)

	cols := newKeyColumns(pl.dims)
	var t proto.ColUInt64
	var ranked proto.ColUInt8
	var v proto.ColUInt64
	results := proto.Results{{Name: "t", Data: &t}, {Name: "ranked", Data: &ranked}}
	for i := range pl.dims {
		results = append(results, proto.ResultColumn{Name: "k" + strconv.Itoa(i), Data: cols[i]})
	}
	results = append(results, proto.ResultColumn{Name: "v", Data: &v})

	n := int(pl.to.Sub(pl.from) / pl.step)
	out := &Timeseries{Source: pl.source, Granularity: pl.gran, From: pl.from, To: pl.to,
		Metric: pl.metric, Dimensions: slices.Clone(r.Dimensions), Timestamps: make([]time.Time, n)}
	if out.Dimensions == nil {
		out.Dimensions = []string{}
	}
	for i := range out.Timestamps {
		out.Timestamps[i] = pl.from.Add(time.Duration(i) * pl.step)
	}
	isRate, factor := pl.metric.rate()
	byKey := map[string]*Series{}
	// Asked first: what arrives in between is then not called complete.
	if out.Complete, err = q.complete(ctx, pl); err != nil {
		return nil, fmt.Errorf("query: timeseries: %w", err)
	}
	err = q.rows(ctx, ch.Query{Body: body, Parameters: params}, results, func(row int) {
		idx := int((int64(t.Row(row)) - pl.from.Unix()) / int64(pl.step.Seconds()))
		if idx < 0 || idx >= n {
			return
		}
		other := len(pl.dims) > 0 && ranked.Row(row) == 0
		key := []any(nil)
		id := "other"
		if !other {
			key = make([]any, len(pl.dims))
			parts := make([]string, len(pl.dims))
			for i := range pl.dims {
				key[i] = cols.value(i, row)
				parts[i] = fmt.Sprint(key[i])
			}
			id = "k:" + strings.Join(parts, "\x00")
		}
		s := byKey[id]
		if s == nil {
			s = &Series{Key: key, Other: other, Values: make([]float64, n)}
			byKey[id] = s
		}
		val := float64(v.Row(row))
		s.total += val
		if isRate {
			val = val * factor / pl.step.Seconds()
		}
		s.Values[idx] += val
	})
	if err != nil {
		return nil, fmt.Errorf("query: timeseries: %w", err)
	}
	for _, s := range byKey {
		out.Series = append(out.Series, *s)
	}
	slices.SortFunc(out.Series, func(a, b Series) int {
		switch {
		case a.Other != b.Other:
			if a.Other {
				return 1
			}
			return -1
		case a.total != b.total:
			if a.total > b.total {
				return -1
			}
			return 1
		}
		return strings.Compare(fmt.Sprint(a.Key), fmt.Sprint(b.Key))
	})
	if out.Series == nil {
		out.Series = []Series{}
	}
	return out, nil
}

// timeseriesSQL builds the query: one row per bucket and key, where keys
// outside the top limit (ranked by the metric's total over the whole range)
// collapse into one row per bucket with ranked = 0.
func (pl plan) timeseriesSQL(db string, limit int) (string, []proto.Parameter) {
	var p params
	table := db + "." + string(pl.source)
	where := pl.where(&p)
	agg := pl.metric.sum(pl.source)
	step := int64(pl.step.Seconds())

	var b strings.Builder
	fmt.Fprintf(&b, "SELECT toUInt64(intDiv(toUnixTimestamp(toDateTime(ts)), %d) * %d) AS t", step, step)
	if len(pl.dims) == 0 {
		b.WriteString(", toUInt8(1) AS ranked")
	} else {
		exprs := make([]string, len(pl.dims))
		for i, d := range pl.dims {
			exprs[i] = d.expr()
		}
		tuple := strings.Join(exprs, ", ")
		if len(exprs) > 1 {
			tuple = "(" + tuple + ")"
		}
		// The ranking reads the same rows as the outer query, so it shares
		// its WHERE and parameters.
		fmt.Fprintf(&b, ", %s IN (SELECT %s FROM %s WHERE %s GROUP BY %s ORDER BY %s DESC, %s LIMIT %d) AS ranked",
			tuple, strings.Join(exprs, ", "), table, where, strings.Join(exprs, ", "), agg, strings.Join(exprs, ", "), limit)
		for i, d := range pl.dims {
			fmt.Fprintf(&b, ", if(ranked, %s, %s) AS k%d", d.expr(), d.zero(), i)
		}
	}
	fmt.Fprintf(&b, ", %s AS v FROM %s WHERE %s GROUP BY t, ranked", agg, table, where)
	for i := range pl.dims {
		fmt.Fprintf(&b, ", k%d", i)
	}
	b.WriteString(" ORDER BY t")
	return b.String(), p.list
}

// keyColumns holds one result column per dimension, typed by its kind.
type keyColumns []proto.ColResult

func newKeyColumns(dims []Dimension) keyColumns {
	cols := make(keyColumns, len(dims))
	for i, d := range dims {
		switch d.Kind {
		case KindIP:
			cols[i] = &proto.ColIPv6{}
		case KindInteger:
			cols[i] = &proto.ColUInt64{}
		default:
			cols[i] = &proto.ColStr{}
		}
	}
	return cols
}

// value returns row's value in column i as its wire type.
func (c keyColumns) value(i, row int) any {
	switch col := c[i].(type) {
	case *proto.ColIPv6:
		return netip.AddrFrom16(col.Row(row)).Unmap().String()
	case *proto.ColUInt64:
		return col.Row(row)
	case *proto.ColStr:
		return col.Row(row)
	}
	return nil
}
