package query

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/proto"
)

// ExportFormat is a file format an export writes.
type ExportFormat string

const (
	ExportParquet ExportFormat = "parquet"
	ExportCSV     ExportFormat = "csv"
)

// ExportFormats lists the formats an export may ask for.
var ExportFormats = []ExportFormat{ExportParquet, ExportCSV}

// Extension is the file name extension of an export in format f.
func (f ExportFormat) Extension() string { return string(f) }

// clickHouseFormat is the ClickHouse output format f is written in.
func (f ExportFormat) clickHouseFormat() (string, bool) {
	switch f {
	case ExportParquet:
		return "Parquet", true
	case ExportCSV:
		return "CSVWithNames", true
	}
	return "", false
}

// ExportRequest writes the raw flows a flow search would page through, all
// of them, to one object in object storage.
type ExportRequest struct {
	TimeRange TimeRange
	Filter    *Filter
	Format    ExportFormat
	// Collection names the ClickHouse named collection that holds the
	// storage's URL and credentials. It is written into SQL, so it must be
	// an identifier; flow-api never sees what it holds.
	Collection string
	// Key is the object's name under the collection's URL. It travels as
	// a query parameter.
	Key string
}

// ExportResult is what an export wrote.
type ExportResult struct {
	// Rows is the flows written; Bytes the size of the object.
	Rows, Bytes uint64
}

// DeniedError is an export ClickHouse refused to let the caller's user
// write: it lacks the flow_export role, the grants on the deployment's
// named collection and bucket, or is read-only (docs/exports.md).
type DeniedError struct{ Err error }

func (e *DeniedError) Error() string {
	return "this tenant's ClickHouse user may not write exports"
}
func (e *DeniedError) Unwrap() error { return e.Err }

// collectionName is what a named collection's name may be.
var collectionName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)

// ValidCollection reports whether name may name a named collection.
func ValidCollection(name string) bool { return collectionName.MatchString(name) }

// CheckExport validates what a caller chooses of an export: the range, at
// most MaxRawRange as for flow search, the filter and the format.
func CheckExport(tr TimeRange, f *Filter, format ExportFormat) error {
	if tr.From.IsZero() || tr.To.IsZero() || !tr.From.Before(tr.To) {
		return invalid("time_range: from must be before to")
	}
	if tr.To.Sub(tr.From) > MaxRawRange {
		return invalid("time_range: covers more than %d days; raw flows answer at most that", int(MaxRawRange.Hours()/24))
	}
	if f != nil {
		if _, err := f.validate(); err != nil {
			return err
		}
	}
	if _, ok := format.clickHouseFormat(); !ok {
		return invalid("format: unknown %q", format)
	}
	return nil
}

// exportColumn is one column of an export's file: its name, the same as
// GET /v1/flows' field, and the expression that computes it from raw.
type exportColumn struct{ name, expr string }

// exportColumns are an export's columns in format f, in GET /v1/flows'
// order. Addresses are written plain, as the API writes them (192.0.2.1,
// never ::ffff:192.0.2.1). Times are Parquet timestamps in UTC, and in CSV
// the API's own form, RFC 3339 to the nanosecond.
func exportColumns(f ExportFormat) []exportColumn {
	var cols []exportColumn
	tm := func(name string) {
		e := "toTimeZone(" + name + ", 'UTC')"
		if f == ExportCSV {
			e = "concat(replaceOne(toString(" + name + ", 'UTC'), ' ', 'T'), 'Z')"
		}
		cols = append(cols, exportColumn{name, e})
	}
	ip := func(name string) {
		cols = append(cols, exportColumn{name, "replaceRegexpOne(IPv6NumToString(" + name + "), '^::ffff:', '')"})
	}
	str := func(name string) { cols = append(cols, exportColumn{name, "CAST(" + name + " AS String)"}) }
	num := func(name string) { cols = append(cols, exportColumn{name, name}) }
	for _, c := range flowColumns() {
		switch c.col.(type) {
		case *proto.ColInt64:
			tm(c.name)
		case *proto.ColIPv6:
			ip(c.name)
		case *proto.ColStr:
			str(c.name)
		case *proto.ColUInt64:
			num(c.name)
		default:
			panic("query: export: no file type for column " + c.name)
		}
	}
	return cols
}

// exportSQL renders r as one statement: ClickHouse selects the flows and
// writes them to the named collection's storage itself, so nothing passes
// through flow-api.
//
// The inner SELECT filters and orders raw by its own columns, and names
// what it computes f_*, since an alias named like a column would replace
// that column in WHERE. The outer one only renames, so the file's columns
// carry GET /v1/flows' names. Flows are oldest first; ordering by the
// minute first lets ClickHouse read in raw's sort order.
func exportSQL(db string, r ExportRequest) (string, []proto.Parameter, error) {
	if err := CheckExport(r.TimeRange, r.Filter, r.Format); err != nil {
		return "", nil, err
	}
	if !ValidCollection(r.Collection) {
		return "", nil, fmt.Errorf("query: export: %q is not a named collection's name", r.Collection)
	}
	if r.Key == "" {
		return "", nil, fmt.Errorf("query: export: no object key")
	}
	format, _ := r.Format.clickHouseFormat()
	var p params
	key := p.add("String", r.Key)
	where := fmt.Sprintf("ts >= fromUnixTimestamp64Nano(toInt64(%d)) AND ts < fromUnixTimestamp64Nano(toInt64(%d))",
		r.TimeRange.From.UnixNano(), r.TimeRange.To.UnixNano())
	if r.Filter != nil {
		where += " AND " + r.Filter.sql(&p)
	}
	cols := exportColumns(r.Format)
	inner := make([]string, len(cols))
	outer := make([]string, len(cols))
	for i, c := range cols {
		inner[i] = c.expr + " AS f_" + c.name
		outer[i] = "f_" + c.name + " AS " + c.name
	}
	body := fmt.Sprintf("INSERT INTO FUNCTION s3(%s, filename = %s, format = '%s') "+
		"SELECT %s FROM (SELECT %s FROM %s.raw WHERE %s ORDER BY toStartOfMinute(ts), ts)",
		r.Collection, key, format, strings.Join(outer, ", "), strings.Join(inner, ", "), db, where)
	return body, p.list, nil
}

// Export runs r: ClickHouse writes the file, as this Q's user, so that
// user's profile and quota bound it like any query. It returns the rows
// written and the object's size, from the query's own progress and
// profile events.
func (q *Q) Export(ctx context.Context, r ExportRequest) (*ExportResult, error) {
	body, ps, err := exportSQL(q.db, r)
	if err != nil {
		return nil, err
	}
	var res ExportResult
	var s3Bytes int64
	err = q.do(ctx, ch.Query{
		Body:       body,
		Parameters: ps,
		OnProgress: func(_ context.Context, p proto.Progress) error {
			res.Rows += p.WroteRows
			return nil
		},
		OnProfileEvents: func(_ context.Context, events []ch.ProfileEvent) error {
			for _, e := range events {
				if e.Type == proto.ProfileIncrement && e.Name == "WriteBufferFromS3Bytes" {
					s3Bytes += e.Value
				}
			}
			return nil
		},
	})
	if ch.IsErr(err, proto.ErrAccessDenied, proto.ErrReadonly) {
		return nil, &DeniedError{Err: err}
	}
	if err != nil {
		return nil, fmt.Errorf("query: export: %w", err)
	}
	res.Bytes = uint64(max(s3Bytes, 0))
	return &res, nil
}
