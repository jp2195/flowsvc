package query

import (
	"context"
	"fmt"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/proto"
)

// Autocomplete limits.
const (
	DefaultValues = 10
	MaxValues     = 50
	maxValueQuery = 100
	// valuesRollupWindow and valuesRawWindow are how far back values are
	// looked for: a day of the hourly rollup for dimensions it carries,
	// an hour of raw flows for the rest.
	valuesRollupWindow = 24 * time.Hour
	valuesRawWindow    = time.Hour
)

// ValuesRequest asks for a dimension's values that saw traffic, matching
// what a person has typed so far.
type ValuesRequest struct {
	Dimension string
	// Q is what was typed: a prefix of an integer or an address, or any
	// part of a string, ignoring case. An exporter also matches by name.
	// "" matches every value.
	Q     string
	Limit int
}

// Values is a ValuesRequest's answer: the busiest matching values first.
type Values struct {
	Source   Source
	From, To time.Time
	Values   []Value
}

// Value is one value, what reference data calls it ("" when nothing, or
// for dimensions it does not name), and its bytes in the window.
type Value struct {
	Value any
	Label string
	Bytes uint64
}

// Values runs r.
func (q *Q) Values(ctx context.Context, r ValuesRequest) (*Values, error) {
	d, ok := lookupDimension(r.Dimension)
	if !ok {
		return nil, invalid("dimension: unknown %q", r.Dimension)
	}
	if len(r.Q) > maxValueQuery {
		return nil, invalid("q: longer than %d bytes", maxValueQuery)
	}
	limit, err := checkLimit(r.Limit, DefaultValues, MaxValues)
	if err != nil {
		return nil, invalid("limit: 1 to %d", MaxValues)
	}
	now := time.Now().UTC()
	out := &Values{Source: SourceRollup1h, To: now.Truncate(time.Hour).Add(time.Hour)}
	out.From = out.To.Add(-valuesRollupWindow)
	where := fmt.Sprintf("ts >= toDateTime(%d, 'UTC') AND ts < toDateTime(%d, 'UTC')", out.From.Unix(), out.To.Unix())
	if !d.Rollup {
		out.Source, out.From, out.To = SourceRaw, now.Add(-valuesRawWindow).Truncate(time.Second), now.Truncate(time.Second)
		where = fmt.Sprintf("ts >= fromUnixTimestamp64Nano(toInt64(%d)) AND ts < fromUnixTimestamp64Nano(toInt64(%d))",
			out.From.UnixNano(), out.To.UnixNano())
	}

	if d.Name != "flow_direction" {
		where += " AND " + once(q.db, out.From, out.To)
	}

	label := "''"
	if d.Name == "exporter_ip" {
		label = "dictGetOrDefault('" + q.db + ".devices_dict', 'name', tuple(exporter_ip), '')"
	}
	var p params
	if r.Q != "" {
		typed := p.add("String", r.Q)
		var match string
		switch d.Kind {
		case KindInteger:
			match = "startsWith(toString(" + d.Name + "), " + typed + ")"
		case KindIP:
			// Addresses in plain form: an IPv4 address without ::ffff:.
			match = "startsWith(replaceRegexpOne(toString(" + d.Name + "), '^::ffff:', ''), " + typed + ")"
			if d.Name == "exporter_ip" {
				match = "(" + match + " OR positionCaseInsensitiveUTF8(" + label + ", " + typed + ") > 0)"
			}
		default:
			match = "positionCaseInsensitiveUTF8(" + d.expr() + ", " + typed + ") > 0"
		}
		where += " AND " + match
	}
	cols := newKeyColumns([]Dimension{d})
	var lab proto.ColStr
	var bytes proto.ColUInt64
	body := fmt.Sprintf("SELECT %s AS v, any(%s) AS label, sum(bytes) AS b FROM %s.%s WHERE %s GROUP BY v ORDER BY b DESC, v LIMIT %d",
		d.expr(), label, q.db, out.Source, where, limit)
	out.Values = []Value{}
	err = q.rows(ctx, ch.Query{Body: body, Parameters: p.list},
		proto.Results{{Name: "v", Data: cols[0]}, {Name: "label", Data: &lab}, {Name: "b", Data: &bytes}}, func(i int) {
			out.Values = append(out.Values, Value{Value: cols.value(0, i), Label: lab.Row(i), Bytes: bytes.Row(i)})
		})
	if err != nil {
		return nil, fmt.Errorf("query: values: %w", err)
	}
	return out, nil
}
