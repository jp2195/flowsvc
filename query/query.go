// Package query turns flow-api's structured queries into ClickHouse SQL and
// runs them. A query names dimensions, a metric and a filter from fixed
// catalogs; dimension and table names reach SQL only from those catalogs,
// and every value a caller supplies travels as a query parameter.
//
// Each query is answered from the cheapest table that can: rollup_1h for a
// granularity of an hour or more, rollup_1m for a minute or more, and raw
// otherwise, or whenever a dimension or filter needs a column the rollups
// lack. Raw queries are limited to a week.
//
// A flow its exporter reported twice, entering and leaving, is counted once
// (see once), unless the query splits or filters by flow_direction.
package query

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/chpool"
	"github.com/ClickHouse/ch-go/proto"
)

// Source is the table a query reads.
type Source string

const (
	SourceRaw      Source = "raw"
	SourceRollup1m Source = "rollup_1m"
	SourceRollup1h Source = "rollup_1h"
)

// MaxRawRange is the longest time range a query may read from raw.
const MaxRawRange = 7 * 24 * time.Hour

// maxBuckets bounds the points in one series.
const maxBuckets = 4000

// Granularities maps each granularity a query may ask for to its length,
// in the order GET /v1/dimensions lists them.
var Granularities = []struct {
	Name   string
	Length time.Duration
}{
	{"10s", 10 * time.Second},
	{"1m", time.Minute},
	{"5m", 5 * time.Minute},
	{"15m", 15 * time.Minute},
	{"1h", time.Hour},
	{"6h", 6 * time.Hour},
	{"1d", 24 * time.Hour},
}

func granularity(name string) (time.Duration, bool) {
	for _, g := range Granularities {
		if g.Name == name {
			return g.Length, true
		}
	}
	return 0, false
}

// InvalidError is a request the caller can fix: an unknown dimension, a
// range too long for its source, a malformed filter.
type InvalidError struct{ msg string }

func (e *InvalidError) Error() string { return e.msg }

func invalid(format string, args ...any) error {
	return &InvalidError{msg: fmt.Sprintf(format, args...)}
}

// IsInvalid reports whether err is the caller's to fix.
func IsInvalid(err error) bool {
	var e *InvalidError
	return errors.As(err, &e)
}

// TimeRange is a half-open interval [From, To).
type TimeRange struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

// plan is a validated query: where it reads, over which buckets, split by
// which dimensions.
type plan struct {
	source   Source
	gran     string
	step     time.Duration
	from, to time.Time // aligned to step
	dims     []Dimension
	metric   Metric
	filter   *Filter
	db       string
	// everyRecord counts each flow record received, second reports of a
	// flow included.
	everyRecord bool
}

// planQuery validates the parts every query shares and chooses its source.
//
// gran "" is a query with no buckets (top-N, Sankey): its range is widened
// to whole minutes, and read from rollup_1h when it falls on whole hours.
func planQuery(db string, tr TimeRange, gran string, dimNames []string, minDims, maxDims int, metric Metric, filter *Filter) (plan, error) {
	var p plan
	bucketed := gran != ""
	step := time.Minute
	if bucketed {
		var ok bool
		if step, ok = granularity(gran); !ok {
			return p, invalid("granularity: unknown %q", gran)
		}
	}
	if tr.From.IsZero() || tr.To.IsZero() || !tr.From.Before(tr.To) {
		return p, invalid("time_range: from must be before to")
	}
	// Align outward to whole buckets, so every bucket is complete.
	aligned := Align(tr, gran)
	from, to := aligned.From, aligned.To
	if n := to.Sub(from) / step; bucketed && n > maxBuckets {
		return p, invalid("time_range: %d buckets of %s; at most %d, so use a coarser granularity", n, gran, maxBuckets)
	}
	if len(dimNames) < minDims || len(dimNames) > maxDims {
		return p, invalid("dimensions: %d to %d", minDims, maxDims)
	}
	rollup := true
	seen := map[string]bool{}
	dims := make([]Dimension, 0, len(dimNames))
	for _, name := range dimNames {
		d, ok := lookupDimension(name)
		if !ok {
			return p, invalid("dimensions: unknown %q", name)
		}
		if seen[name] {
			return p, invalid("dimensions: %q twice", name)
		}
		seen[name] = true
		rollup = rollup && d.Rollup
		dims = append(dims, d)
	}
	if !contains(Metrics, metric) {
		return p, invalid("metric: unknown %q", metric)
	}
	if filter != nil {
		ok, err := filter.validate()
		if err != nil {
			return p, err
		}
		rollup = rollup && ok
	}
	hourly := step >= time.Hour || (!bucketed && from.Unix()%3600 == 0 && to.Unix()%3600 == 0)
	src := SourceRaw
	switch {
	case rollup && hourly:
		src = SourceRollup1h
	case rollup && step >= time.Minute:
		src = SourceRollup1m
	}
	// The range asked for, not the one widened to whole buckets: a week
	// that starts between two of them is still a week.
	if src == SourceRaw && tr.To.Sub(tr.From) > MaxRawRange {
		why := "a granularity under 1m"
		if !rollup {
			why = "a dimension or filter the rollups do not carry"
		}
		return p, invalid("time_range: this query needs raw flows (%s), which answer at most %d days", why, int(MaxRawRange.Hours()/24))
	}
	return plan{source: src, gran: gran, step: step, from: from, to: to, dims: dims,
		metric: metric, filter: filter, db: db}, nil
}

// Align returns the whole buckets a query over tr at gran is answered for:
// requests that differ only within one share an answer. gran "" is a query
// with no buckets, and a range or granularity that would be refused comes
// back as it was.
func Align(tr TimeRange, gran string) TimeRange {
	step := time.Minute
	if gran != "" {
		var ok bool
		if step, ok = granularity(gran); !ok {
			return tr
		}
	}
	if tr.From.IsZero() || tr.To.IsZero() || !tr.From.Before(tr.To) {
		return tr
	}
	sec := int64(step.Seconds())
	return TimeRange{From: time.Unix(tr.From.Unix()/sec*sec, 0).UTC(), To: time.Unix((tr.To.Unix()+sec-1)/sec*sec, 0).UTC()}
}

// where renders the time range and filter, adding values to p. Flows
// reported twice are left out but once, unless the query asks about
// directions itself.
func (pl plan) where(p *params) string {
	w := fmt.Sprintf("ts >= toDateTime(%d, 'UTC') AND ts < toDateTime(%d, 'UTC')", pl.from.Unix(), pl.to.Unix())
	if pl.filter != nil {
		w += " AND " + pl.filter.sql(p)
	}
	byDirection := pl.filter.uses("flow_direction") ||
		slices.ContainsFunc(pl.dims, func(d Dimension) bool { return d.Name == "flow_direction" })
	if !pl.everyRecord && !byDirection {
		w += " AND " + once(pl.db, pl.from, pl.to)
	}
	return w
}

// once is the condition that a row of raw or a rollup is not the second
// report of a flow: one metered leaving the exporter whose input interface
// also meters what enters. schema.sql, at flows.ingress_metered, says why.
// from and to bound the days looked at, and must cover the query's range.
func once(db string, from, to time.Time) string {
	const date = "2006-01-02"
	return fmt.Sprintf("(flow_direction != 1 OR (toDate(ts, 'UTC'), exporter_ip, in_if) NOT IN "+
		"(SELECT day, exporter_ip, in_if FROM %s.ingress_metered WHERE day BETWEEN '%s' AND '%s'))",
		db, from.UTC().Format(date), to.UTC().Format(date))
}

// Q runs queries against one database through a connection pool.
type Q struct {
	pool   *chpool.Pool
	db     string
	heldBy heldCache
}

// New returns a Q over pool, reading database db. db must be an
// identifier; it is written into SQL.
func New(pool *chpool.Pool, db string) *Q { return &Q{pool: pool, db: db} }

// do runs query, turning ClickHouse's refusals under its user's settings
// profile or quota into LimitError and QuotaError.
func (q *Q) do(ctx context.Context, query ch.Query) error {
	err := q.pool.Do(ctx, query)
	switch {
	case err == nil:
		return nil
	case ch.IsErr(err, proto.ErrTooManyRows, proto.ErrTooManyRowsOrBytes):
		return &LimitError{Limit: "rows read", Err: err}
	case ch.IsErr(err, proto.ErrTimeoutExceeded), errors.Is(err, context.DeadlineExceeded):
		// ClickHouse's own limit, or the caller's deadline before it.
		return &LimitError{Limit: "execution time", Err: err}
	case ch.IsErr(err, proto.ErrMemoryLimitExceeded):
		return &LimitError{Limit: "memory", Err: err}
	case ch.IsErr(err, proto.ErrQuotaExceeded, proto.ErrTooManySimultaneousQueries):
		return &QuotaError{Err: err}
	}
	return err
}

// rows runs query and calls row for each row of its result, as each block
// of it arrives. ClickHouse may answer in several blocks, and ch-go decodes
// each into res's columns over the one before. res becomes query.Result.
func (q *Q) rows(ctx context.Context, query ch.Query, res proto.Results, row func(i int)) error {
	query.Result = res
	query.OnResult = func(_ context.Context, b proto.Block) error {
		for i := range b.Rows {
			row(i)
		}
		return nil
	}
	return q.do(ctx, query)
}

// LimitError is a query ClickHouse stopped at one of the caller's limits:
// rows read, execution time or memory. Narrowing the query may help.
type LimitError struct {
	Limit string
	Err   error
}

func (e *LimitError) Error() string { return "the query exceeded the " + e.Limit + " limit" }
func (e *LimitError) Unwrap() error { return e.Err }

// QuotaError is a query ClickHouse refused because the caller's quota is
// used up or it already has too many queries running. Waiting may help.
type QuotaError struct{ Err error }

func (e *QuotaError) Error() string { return "the quota for queries is used up" }
func (e *QuotaError) Unwrap() error { return e.Err }
