package query

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/proto"
)

// FlowsRequest pages through raw flows, newest first.
type FlowsRequest struct {
	TimeRange TimeRange
	Filter    *Filter
	// Limit is the page size. 0 means DefaultFlowsLimit.
	Limit int
	// Cursor is the previous page's NextCursor, or "" for the first page.
	Cursor string
}

// Flow-search limits.
const (
	DefaultFlowsLimit = 100
	MaxFlowsLimit     = 1000
	// maxCursorSkip bounds a cursor's skip, which becomes an OFFSET. A real
	// skip counts flows sharing one nanosecond ts, which one datagram
	// bounds (a 64 KiB datagram holds about 1,500 flows at most), so only
	// a forged cursor exceeds it. The cursor is not signed: with the skip
	// bounded, a forged one asks for nothing a fresh request could not.
	maxCursorSkip = 65536
)

// Flow is one raw flow record, enriched as stored.
type Flow struct {
	Time, FlowStart, FlowEnd   time.Time
	ExporterIP                 string
	ExporterName, ExporterSite string
	FlowType                   string
	SrcAddr, DstAddr           string
	SrcPort, DstPort           uint64
	Proto, TCPFlags            uint64
	Bytes, Packets             uint64
	SamplingRate               uint64
	InIf, OutIf                uint64
	SrcAS, DstAS               uint64
	SrcSite, DstSite           string
	SrcRole, DstRole           string
	NextHop                    string
	SrcVLAN, DstVLAN           uint64
}

// Flows is one page.
type Flows struct {
	From, To time.Time
	Flows    []Flow
	// NextCursor fetches the next page; "" when this is the last.
	NextCursor string
}

// flowColumn is one selected column: its expression, where it is read
// into, and how a row's value is set on a Flow.
type flowColumn struct {
	name, expr string
	col        proto.ColResult
	set        func(f *Flow, row int)
}

func flowColumns() []flowColumn {
	var cols []flowColumn
	nanos := func(name, expr string, field func(*Flow) *time.Time) {
		c := &proto.ColInt64{}
		cols = append(cols, flowColumn{name, "toUnixTimestamp64Nano(" + expr + ")", c,
			func(f *Flow, row int) { *field(f) = time.Unix(0, c.Row(row)).UTC() }})
	}
	ip := func(name string, field func(*Flow) *string) {
		c := &proto.ColIPv6{}
		cols = append(cols, flowColumn{name, name, c,
			func(f *Flow, row int) { *field(f) = netip.AddrFrom16(c.Row(row)).Unmap().String() }})
	}
	str := func(name string, field func(*Flow) *string) {
		c := &proto.ColStr{}
		cols = append(cols, flowColumn{name, "CAST(" + name + " AS String)", c,
			func(f *Flow, row int) { *field(f) = c.Row(row) }})
	}
	num := func(name string, field func(*Flow) *uint64) {
		c := &proto.ColUInt64{}
		cols = append(cols, flowColumn{name, "toUInt64(" + name + ")", c,
			func(f *Flow, row int) { *field(f) = c.Row(row) }})
	}
	nanos("ts", "ts", func(f *Flow) *time.Time { return &f.Time })
	nanos("flow_start", "flow_start", func(f *Flow) *time.Time { return &f.FlowStart })
	nanos("flow_end", "flow_end", func(f *Flow) *time.Time { return &f.FlowEnd })
	ip("exporter_ip", func(f *Flow) *string { return &f.ExporterIP })
	str("exporter_name", func(f *Flow) *string { return &f.ExporterName })
	str("exporter_site", func(f *Flow) *string { return &f.ExporterSite })
	str("flow_type", func(f *Flow) *string { return &f.FlowType })
	ip("src_addr", func(f *Flow) *string { return &f.SrcAddr })
	ip("dst_addr", func(f *Flow) *string { return &f.DstAddr })
	num("src_port", func(f *Flow) *uint64 { return &f.SrcPort })
	num("dst_port", func(f *Flow) *uint64 { return &f.DstPort })
	num("proto", func(f *Flow) *uint64 { return &f.Proto })
	num("tcp_flags", func(f *Flow) *uint64 { return &f.TCPFlags })
	num("bytes", func(f *Flow) *uint64 { return &f.Bytes })
	num("packets", func(f *Flow) *uint64 { return &f.Packets })
	num("sampling_rate", func(f *Flow) *uint64 { return &f.SamplingRate })
	num("in_if", func(f *Flow) *uint64 { return &f.InIf })
	num("out_if", func(f *Flow) *uint64 { return &f.OutIf })
	num("src_as", func(f *Flow) *uint64 { return &f.SrcAS })
	num("dst_as", func(f *Flow) *uint64 { return &f.DstAS })
	str("src_site", func(f *Flow) *string { return &f.SrcSite })
	str("dst_site", func(f *Flow) *string { return &f.DstSite })
	str("src_role", func(f *Flow) *string { return &f.SrcRole })
	str("dst_role", func(f *Flow) *string { return &f.DstRole })
	ip("next_hop", func(f *Flow) *string { return &f.NextHop })
	num("src_vlan", func(f *Flow) *uint64 { return &f.SrcVLAN })
	num("dst_vlan", func(f *Flow) *uint64 { return &f.DstVLAN })
	return cols
}

// cursor is where a page ends: the last flow's ts, and how many flows at
// exactly that ts have been returned already (many flows from one datagram
// share it). fp ties the cursor to the query it came from.
type cursor struct {
	TS   int64  `json:"t"`
	Skip int    `json:"s"`
	FP   string `json:"q"`
}

// fingerprint identifies a flow search's range and filter, so a cursor
// cannot be replayed against a different one.
func fingerprint(from, to time.Time, f *Filter) string {
	b, _ := json.Marshal(struct {
		F, T int64
		Q    *Filter
	}{from.UnixNano(), to.UnixNano(), f})
	h := sha256.Sum256(b)
	return base64.RawURLEncoding.EncodeToString(h[:9])
}

func (c cursor) encode() string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(s, fp string) (cursor, error) {
	var c cursor
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil || json.Unmarshal(b, &c) != nil || c.Skip < 0 || c.Skip > maxCursorSkip {
		return c, invalid("cursor: not one this API issued")
	}
	if c.FP != fp {
		return c, invalid("cursor: issued for a different time range or filter")
	}
	return c, nil
}

// Flows runs r. Flows are read from raw, newest first, over at most
// MaxRawRange; the range is used as given, not widened.
func (q *Q) Flows(ctx context.Context, r FlowsRequest) (*Flows, error) {
	tr := r.TimeRange
	if tr.From.IsZero() || tr.To.IsZero() || !tr.From.Before(tr.To) {
		return nil, invalid("from must be before to")
	}
	if tr.To.Sub(tr.From) > MaxRawRange {
		return nil, invalid("the range covers more than %d days; raw flows answer at most that", int(MaxRawRange.Hours()/24))
	}
	if r.Filter != nil {
		if _, err := r.Filter.validate(); err != nil {
			return nil, err
		}
	}
	limit, err := checkLimit(r.Limit, DefaultFlowsLimit, MaxFlowsLimit)
	if err != nil {
		return nil, err
	}
	fp := fingerprint(tr.From, tr.To, r.Filter)
	var cur cursor
	if r.Cursor != "" {
		if cur, err = decodeCursor(r.Cursor, fp); err != nil {
			return nil, err
		}
	}

	var p params
	where := fmt.Sprintf("ts >= fromUnixTimestamp64Nano(toInt64(%d)) AND ts < fromUnixTimestamp64Nano(toInt64(%d))",
		tr.From.UnixNano(), tr.To.UnixNano())
	if r.Cursor != "" {
		where += fmt.Sprintf(" AND ts <= fromUnixTimestamp64Nano(toInt64(%d))", cur.TS)
	}
	if r.Filter != nil {
		where += " AND " + r.Filter.sql(&p)
	}
	cols := flowColumns()
	selects := make([]string, len(cols))
	order := make([]string, len(cols))
	results := make(proto.Results, len(cols))
	for i, c := range cols {
		// The f_ prefix matters: ClickHouse resolves an alias before a
		// column of the same name, so "... AS ts" would replace ts in
		// WHERE with its nanosecond count.
		alias := "f_" + c.name
		selects[i] = c.expr + " AS " + alias
		order[i] = alias
		results[i] = proto.ResultColumn{Name: alias, Data: c.col}
	}
	// Newest first; then every column, so the order of flows sharing a ts
	// is fixed and the cursor's skip counts the same rows each time. Flows
	// identical in every column are interchangeable. Leading with raw's
	// first sorting key lets ClickHouse read the newest minutes first and
	// stop: on 186M rows it read 15M instead of all of them.
	order[0] = "toStartOfMinute(ts) DESC, f_ts DESC"
	body := fmt.Sprintf("SELECT %s FROM %s.raw WHERE %s ORDER BY %s LIMIT %d OFFSET %d",
		strings.Join(selects, ", "), q.db, where, strings.Join(order, ", "), limit+1, cur.Skip)
	out := &Flows{From: tr.From.UTC(), To: tr.To.UTC(), Flows: make([]Flow, 0, limit)}
	n := 0
	err = q.rows(ctx, ch.Query{Body: body, Parameters: p.list}, results, func(row int) {
		// The query asks for one row more than limit, only to learn
		// whether there are more.
		if n++; n > limit {
			return
		}
		var f Flow
		for _, c := range cols {
			c.set(&f, row)
		}
		out.Flows = append(out.Flows, f)
	})
	if err != nil {
		return nil, fmt.Errorf("query: flows: %w", err)
	}
	if n > limit {
		last := out.Flows[limit-1].Time.UnixNano()
		skip := 0
		for _, f := range out.Flows {
			if f.Time.UnixNano() == last {
				skip++
			}
		}
		if r.Cursor != "" && last == cur.TS {
			skip += cur.Skip
		}
		out.NextCursor = cursor{TS: last, Skip: skip, FP: fp}.encode()
	}
	return out, nil
}
