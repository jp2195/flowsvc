package query

import (
	"context"
	"fmt"
	"net/netip"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/proto"
)

// Coverage limits.
const (
	DefaultCoverageHours = 24
	MaxCoverageHours     = 720
	DefaultUnmatched     = 10
	MaxUnmatched         = 100
	// unmatchedWindow is how far back the unmatched blocks are read: from
	// raw flows, so an hour rather than the coverage window.
	unmatchedWindow = time.Hour
)

// CoverageRequest asks how much traffic reference data describes.
type CoverageRequest struct {
	// Hours is the window the fractions and counts cover, ending now.
	Hours int
	// Unmatched is how many unmatched blocks to return.
	Unmatched int
}

// Coverage is how much traffic reference data describes.
type Coverage struct {
	From, To time.Time
	// Bytes is all traffic in the window; SrcSiteKnown and DstSiteKnown
	// the bytes whose source or destination had a site.
	Bytes, SrcSiteKnown, DstSiteKnown uint64
	// ExportersSeen sent traffic in the window; ExportersNamed of them
	// have a name. Likewise interfaces, by exporter and ifIndex.
	ExportersSeen, ExportersNamed   uint64
	InterfacesSeen, InterfacesNamed uint64
	// UnmatchedFrom..UnmatchedTo is the window of Blocks.
	UnmatchedFrom, UnmatchedTo time.Time
	// Blocks are the busiest /24s (IPv4) and /48s (IPv6) whose addresses
	// had no site, as source or destination, largest first.
	Blocks []Block
}

// Block is an address block and its bytes.
type Block struct {
	Prefix netip.Prefix
	Bytes  uint64
}

// Coverage runs r.
func (q *Q) Coverage(ctx context.Context, r CoverageRequest) (*Coverage, error) {
	hours, err := checkLimit(r.Hours, DefaultCoverageHours, MaxCoverageHours)
	if err != nil {
		return nil, invalid("hours: 1 to %d", MaxCoverageHours)
	}
	n, err := checkLimit(r.Unmatched, DefaultUnmatched, MaxUnmatched)
	if err != nil {
		return nil, invalid("unmatched: 1 to %d", MaxUnmatched)
	}
	now := time.Now().UTC()
	to := now.Truncate(time.Hour).Add(time.Hour)
	out := &Coverage{From: to.Add(-time.Duration(hours) * time.Hour), To: to,
		UnmatchedFrom: now.Add(-unmatchedWindow).Truncate(time.Second), UnmatchedTo: now.Truncate(time.Second)}
	window := fmt.Sprintf("ts >= toDateTime(%d, 'UTC') AND ts < toDateTime(%d, 'UTC')", out.From.Unix(), out.To.Unix())
	rollup := q.db + ".rollup_1h"

	var total, src, dst proto.ColUInt64
	if err := q.do(ctx, ch.Query{
		Body: "SELECT sum(bytes) AS total, sumIf(bytes, src_site != '') AS src, sumIf(bytes, dst_site != '') AS dst " +
			"FROM " + rollup + " WHERE " + window + " AND " + once(q.db, out.From, out.To),
		Result: proto.Results{{Name: "total", Data: &total}, {Name: "src", Data: &src}, {Name: "dst", Data: &dst}},
	}); err != nil {
		return nil, fmt.Errorf("query: coverage: %w", err)
	}
	if total.Rows() == 1 {
		out.Bytes, out.SrcSiteKnown, out.DstSiteKnown = total.Row(0), src.Row(0), dst.Row(0)
	}

	var seen, named proto.ColUInt64
	if err := q.do(ctx, ch.Query{
		Body: "SELECT count() AS seen, countIf(dictGetOrDefault('" + q.db + ".devices_dict', 'name', tuple(exporter_ip), '') != '') AS named " +
			"FROM (SELECT DISTINCT exporter_ip FROM " + rollup + " WHERE " + window + ")",
		Result: proto.Results{{Name: "seen", Data: &seen}, {Name: "named", Data: &named}},
	}); err != nil {
		return nil, fmt.Errorf("query: coverage: %w", err)
	}
	out.ExportersSeen, out.ExportersNamed = seen.Row(0), named.Row(0)

	seen.Reset()
	named.Reset()
	if err := q.do(ctx, ch.Query{
		Body: "SELECT count() AS seen, countIf(dictGetOrDefault('" + q.db + ".interfaces_dict', 'name', tuple(exporter_ip, if_index), '') != '') AS named " +
			"FROM (SELECT DISTINCT exporter_ip, arrayJoin([in_if, out_if]) AS if_index FROM " + rollup + " WHERE " + window + ") WHERE if_index != 0",
		Result: proto.Results{{Name: "seen", Data: &seen}, {Name: "named", Data: &named}},
	}); err != nil {
		return nil, fmt.Errorf("query: coverage: %w", err)
	}
	out.InterfacesSeen, out.InterfacesNamed = seen.Row(0), named.Row(0)

	// The unmatched blocks: each side of a flow with no site, its address
	// cut to a /24 (IPv4, stored v4-mapped: /120) or a /48.
	raw := fmt.Sprintf("ts >= fromUnixTimestamp64Nano(toInt64(%d)) AND ts < fromUnixTimestamp64Nano(toInt64(%d))",
		out.UnmatchedFrom.UnixNano(), out.UnmatchedTo.UnixNano())
	first := once(q.db, out.UnmatchedFrom, out.UnmatchedTo)
	block := func(col string) string {
		mapped := col + " BETWEEN toIPv6('::ffff:0.0.0.0') AND toIPv6('::ffff:255.255.255.255')"
		return "tupleElement(IPv6CIDRToRange(" + col + ", if(" + mapped + ", 120, 48)), 1) AS block, toUInt8(if(" + mapped + ", 120, 48)) AS bits"
	}
	var addr proto.ColIPv6
	var bits proto.ColUInt8
	var sum proto.ColUInt64
	out.Blocks = []Block{}
	err = q.rows(ctx, ch.Query{
		Body: "SELECT block, bits, sum(b) AS sum FROM (" +
			"SELECT " + block("src_addr") + ", bytes AS b FROM " + q.db + ".raw WHERE " + raw + " AND " + first + " AND src_site = '' AND src_addr != toIPv6('::') " +
			"UNION ALL " +
			"SELECT " + block("dst_addr") + ", bytes AS b FROM " + q.db + ".raw WHERE " + raw + " AND " + first + " AND dst_site = '' AND dst_addr != toIPv6('::')" +
			") GROUP BY block, bits ORDER BY sum DESC, block LIMIT " + fmt.Sprint(n),
	}, proto.Results{{Name: "block", Data: &addr}, {Name: "bits", Data: &bits}, {Name: "sum", Data: &sum}}, func(i int) {
		a := netip.AddrFrom16(addr.Row(i))
		b := int(bits.Row(i))
		if a.Is4In6() {
			a, b = a.Unmap(), b-96
		}
		out.Blocks = append(out.Blocks, Block{Prefix: netip.PrefixFrom(a, b), Bytes: sum.Row(i)})
	})
	if err != nil {
		return nil, fmt.Errorf("query: coverage: %w", err)
	}
	return out, nil
}
