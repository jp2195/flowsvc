package query

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"slices"
	"strconv"
	"time"

	"github.com/ClickHouse/ch-go"
	"github.com/ClickHouse/ch-go/proto"
)

// Exporter-view limits.
const (
	// DefaultWindow is the window an exporter view covers when the request
	// names none.
	DefaultWindow = time.Hour
	// MinWindow and MaxWindow bound it: no shorter than RecentWindow, so a
	// silent exporter can still be in the window, and no longer than a
	// week of rollup_1m.
	MinWindow = 10 * time.Minute
	MaxWindow = 7 * 24 * time.Hour
	// RecentWindow is how far back raw flows are read for flow types and
	// sampling rates; an exporter with no flows in it is silent.
	RecentWindow = 10 * time.Minute
	// maxSamplingRates bounds the distinct nonzero sampling rates listed
	// per exporter (sFlow agents can sample each interface differently).
	maxSamplingRates = 16
	// maxSeriesPoints bounds an exporter's flows-per-second series: its
	// granularity is the finest that fits.
	maxSeriesPoints = 200
)

// ErrNotFound is an exporter that sent no flows in the window.
var ErrNotFound = errors.New("query: no flows from this exporter in the window")

// ParseWindow reads a window as the API takes it: a whole number of
// minutes, hours or days ("15m", "1h", "7d"), from MinWindow to MaxWindow.
// "" is DefaultWindow.
func ParseWindow(s string) (time.Duration, error) {
	if s == "" {
		return DefaultWindow, nil
	}
	bad := invalid("window: a whole number of minutes, hours or days, such as 15m, 1h or 7d, from %s to %dd",
		FormatWindow(MinWindow), int(MaxWindow.Hours()/24))
	if len(s) < 2 || len(s) > 8 || s[0] < '1' || s[0] > '9' {
		return 0, bad
	}
	n, err := strconv.Atoi(s[:len(s)-1])
	if err != nil {
		return 0, bad
	}
	var unit time.Duration
	switch s[len(s)-1] {
	case 'm':
		unit = time.Minute
	case 'h':
		unit = time.Hour
	case 'd':
		unit = 24 * time.Hour
	default:
		return 0, bad
	}
	w := time.Duration(n) * unit
	if w < MinWindow || w > MaxWindow {
		return 0, bad
	}
	return w, nil
}

// FormatWindow writes a window in ParseWindow's form, in its largest whole
// unit.
func FormatWindow(w time.Duration) string {
	switch {
	case w%(24*time.Hour) == 0:
		return strconv.Itoa(int(w/(24*time.Hour))) + "d"
	case w%time.Hour == 0:
		return strconv.Itoa(int(w/time.Hour)) + "h"
	}
	return strconv.Itoa(int(w/time.Minute)) + "m"
}

// checkWindow validates a request's window; 0 is DefaultWindow.
func checkWindow(w time.Duration) (time.Duration, error) {
	if w == 0 {
		return DefaultWindow, nil
	}
	if w < MinWindow || w > MaxWindow || w%time.Minute != 0 {
		return 0, invalid("window: whole minutes from %s to %dd", FormatWindow(MinWindow), int(MaxWindow.Hours()/24))
	}
	return w, nil
}

// ExportersRequest asks for every exporter seen in traffic in the window.
type ExportersRequest struct {
	// Window ends now; 0 means DefaultWindow.
	Window time.Duration
}

// ExporterRequest asks for one exporter.
type ExporterRequest struct {
	Exporter netip.Addr
	Window   time.Duration
}

// Exporters is what ClickHouse knows of the exporters seen in the window.
type Exporters struct {
	// From..To is the window: whole minutes, To the end of the current
	// one, as rollup_1m holds them. Rates are over From..Now.
	From, To, Now time.Time
	// RecentFrom..Now is the raw window flow types and sampling rates
	// come from.
	RecentFrom time.Time
	// Exporters are ordered by address.
	Exporters []ExporterTraffic
}

// ExporterTraffic is one exporter, as its flows show it.
type ExporterTraffic struct {
	// IP is the exporter's address, IPv4 unmapped.
	IP netip.Addr
	// Name and Site are reference data's, "" when it has none.
	Name, Site string
	// FlowTypes are the export protocols seen in the recent window, and
	// SamplingRates the distinct sampling rates, ascending, up to
	// maxSamplingRates nonzero ones; 0 among them means flows that came
	// with no rate, stored unscaled. Both are empty for an exporter
	// silent in the recent window.
	FlowTypes     []string
	SamplingRates []uint64
	// FlowsPerSecond and BytesPerSecond average the window: the flow
	// records it sent, and the traffic they describe, each flow once.
	FlowsPerSecond, BytesPerSecond float64
	// LastSeen is the last flow's time: to the nanosecond when it was in
	// the recent window, else the start of its minute.
	LastSeen time.Time
	// Recent is true when the exporter sent flows in the recent window.
	Recent bool
}

// ExporterDetail is one exporter and its flows per second over the window.
type ExporterDetail struct {
	Exporters
	Exporter ExporterTraffic
	// Granularity is the series' bucket, Timestamps the buckets' starts
	// and FlowsPerSecond one value each, up to the last bucket that is over.
	Granularity    string
	Timestamps     []time.Time
	FlowsPerSecond []float64
}

// Exporters runs r.
func (q *Q) Exporters(ctx context.Context, r ExportersRequest) (*Exporters, error) {
	w, err := checkWindow(r.Window)
	if err != nil {
		return nil, err
	}
	return q.exporters(ctx, w, netip.Addr{})
}

// Exporter runs r. An exporter with no flows in the window is ErrNotFound.
func (q *Q) Exporter(ctx context.Context, r ExporterRequest) (*ExporterDetail, error) {
	w, err := checkWindow(r.Window)
	if err != nil {
		return nil, err
	}
	if !r.Exporter.IsValid() {
		return nil, invalid("exporter: an address is required")
	}
	ip := r.Exporter.Unmap()
	ex, err := q.exporters(ctx, w, ip)
	if err != nil {
		return nil, err
	}
	if len(ex.Exporters) == 0 {
		return nil, ErrNotFound
	}
	out := &ExporterDetail{Exporters: *ex, Exporter: ex.Exporters[0]}
	out.Exporters.Exporters = nil

	// The series is a flows timeseries filtered to the exporter, at the
	// finest granularity that keeps it under maxSeriesPoints.
	gran, step := seriesGranularity(w)
	value, _ := json.Marshal(ip.String())
	ts, err := q.timeseries(ctx, TimeseriesRequest{
		TimeRange:   TimeRange{From: ex.From, To: ex.To},
		Granularity: gran, Metric: MetricFlows,
		Filter: &Filter{Dimension: "exporter_ip", Op: OpIn, Values: []json.RawMessage{value}},
	}, true)
	if err != nil {
		return nil, fmt.Errorf("query: exporter: %w", err)
	}
	// The bucket still filling would read as a drop, so it is left off.
	n := len(ts.Timestamps)
	for n > 0 && ts.Timestamps[n-1].Add(step).After(ex.Now) {
		n--
	}
	out.Granularity, out.Timestamps = gran, ts.Timestamps[:n]
	out.FlowsPerSecond = make([]float64, n)
	if len(ts.Series) > 0 {
		for i, v := range ts.Series[0].Values[:n] {
			out.FlowsPerSecond[i] = v / step.Seconds()
		}
	}
	return out, nil
}

// seriesGranularity is the finest granularity, a minute or more, that
// splits w into at most maxSeriesPoints buckets.
func seriesGranularity(w time.Duration) (string, time.Duration) {
	for _, g := range Granularities {
		if g.Length >= time.Minute && w/g.Length <= maxSeriesPoints {
			return g.Name, g.Length
		}
	}
	last := Granularities[len(Granularities)-1]
	return last.Name, last.Length
}

// window returns the window's bounds for w at now: whole minutes, ending
// with the current one.
func window(w time.Duration, now time.Time) (from, to time.Time) {
	to = now.UTC().Truncate(time.Minute).Add(time.Minute)
	return to.Add(-w), to
}

// exporters reads every exporter's traffic in the window, or only, when
// it is valid, only's.
func (q *Q) exporters(ctx context.Context, w time.Duration, only netip.Addr) (*Exporters, error) {
	now := time.Now().UTC()
	from, to := window(w, now)
	out := &Exporters{From: from, To: to, Now: now, RecentFrom: now.Add(-RecentWindow)}
	var p params
	filter := ""
	if only.IsValid() {
		filter = " AND exporter_ip = " + p.add("IPv6", only.String())
	}

	// The window, from rollup_1m: what was sent, and the last minute it
	// was sent in.
	var (
		addr        proto.ColIPv6
		flows, byts proto.ColUInt64
		last        proto.ColUInt32
		name, site  proto.ColStr
	)
	secs := now.Sub(from).Seconds()
	byIP := map[netip.Addr]*ExporterTraffic{}
	err := q.rows(ctx, ch.Query{
		Body: fmt.Sprintf("SELECT exporter_ip, sum(flows) AS f, sumIf(bytes, %[5]s) AS b, toUnixTimestamp(max(ts)) AS last, "+
			"dictGetOrDefault('%[1]s.devices_dict', 'name', tuple(exporter_ip), '') AS name, "+
			"dictGetOrDefault('%[1]s.devices_dict', 'site', tuple(exporter_ip), '') AS site "+
			"FROM %[1]s.rollup_1m WHERE ts >= toDateTime(%[2]d, 'UTC') AND ts < toDateTime(%[3]d, 'UTC')%[4]s "+
			"GROUP BY exporter_ip", q.db, from.Unix(), to.Unix(), filter, once(q.db, from, to)),
		Parameters: p.list,
	}, proto.Results{{Name: "exporter_ip", Data: &addr}, {Name: "f", Data: &flows}, {Name: "b", Data: &byts},
		{Name: "last", Data: &last}, {Name: "name", Data: &name}, {Name: "site", Data: &site}}, func(i int) {
		ip := netip.AddrFrom16(addr.Row(i)).Unmap()
		byIP[ip] = &ExporterTraffic{IP: ip, Name: name.Row(i), Site: site.Row(i),
			FlowsPerSecond: float64(flows.Row(i)) / secs, BytesPerSecond: float64(byts.Row(i)) / secs,
			LastSeen: time.Unix(int64(last.Row(i)), 0).UTC(), FlowTypes: []string{}, SamplingRates: []uint64{}}
	})
	if err != nil {
		return nil, fmt.Errorf("query: exporters: %w", err)
	}

	// The recent window, from raw: which protocols and sampling rates, and
	// exactly when the last flow came.
	var (
		raddr     proto.ColIPv6
		types     = proto.NewArray[string](new(proto.ColStr))
		rates     = proto.NewArray[uint32](new(proto.ColUInt32))
		unscaled  proto.ColUInt64
		lastNanos proto.ColInt64
	)
	err = q.rows(ctx, ch.Query{
		Body: fmt.Sprintf("SELECT exporter_ip, arraySort(groupUniqArray(CAST(flow_type AS String))) AS types, "+
			"arraySort(groupUniqArrayIf(%[5]d)(sampling_rate, sampling_rate != 0)) AS rates, "+
			"countIf(sampling_rate = 0) AS unscaled, toUnixTimestamp64Nano(max(ts)) AS last "+
			"FROM %[1]s.raw WHERE ts >= fromUnixTimestamp64Nano(toInt64(%[2]d)) AND ts <= fromUnixTimestamp64Nano(toInt64(%[3]d))%[4]s "+
			"GROUP BY exporter_ip", q.db, out.RecentFrom.UnixNano(), now.UnixNano(), filter, maxSamplingRates),
		Parameters: p.list,
	}, proto.Results{{Name: "exporter_ip", Data: &raddr}, {Name: "types", Data: types}, {Name: "rates", Data: rates},
		{Name: "unscaled", Data: &unscaled}, {Name: "last", Data: &lastNanos}}, func(i int) {
		ip := netip.AddrFrom16(raddr.Row(i)).Unmap()
		e := byIP[ip]
		if e == nil {
			// Flows written between the two reads; the rollup holds them
			// by the next request.
			return
		}
		e.Recent = true
		e.FlowTypes = types.Row(i)
		if unscaled.Row(i) > 0 {
			e.SamplingRates = append(e.SamplingRates, 0)
		}
		for _, r := range rates.Row(i) {
			e.SamplingRates = append(e.SamplingRates, uint64(r))
		}
		e.LastSeen = time.Unix(0, lastNanos.Row(i)).UTC()
	})
	if err != nil {
		return nil, fmt.Errorf("query: exporters: %w", err)
	}

	out.Exporters = make([]ExporterTraffic, 0, len(byIP))
	for _, e := range byIP {
		out.Exporters = append(out.Exporters, *e)
	}
	slices.SortFunc(out.Exporters, func(a, b ExporterTraffic) int { return a.IP.Compare(b.IP) })
	return out, nil
}

// InterfacesRequest asks for one exporter's interfaces seen in traffic.
type InterfacesRequest struct {
	Exporter netip.Addr
	Window   time.Duration
}

// Interfaces is an exporter's interfaces, as the window's flows show them.
type Interfaces struct {
	Exporter      netip.Addr
	From, To, Now time.Time
	// Interfaces are ordered by traffic, in and out, largest first.
	Interfaces []Interface
}

// Interface is one interface: its traffic, and what reference data says
// of it.
type Interface struct {
	IfIndex           uint64
	Name, Description string
	// SpeedBps is 0 when reference data has no speed.
	SpeedBps uint64
	// InBps and OutBps average the window; InP95 and OutP95 are the 95th
	// percentile of its minutes (a minute with no flows counts as 0).
	InBps, OutBps float64
	InP95, OutP95 float64
}

// ExporterInterfaces runs r. An exporter with no flows in the window is
// ErrNotFound.
func (q *Q) ExporterInterfaces(ctx context.Context, r InterfacesRequest) (*Interfaces, error) {
	w, err := checkWindow(r.Window)
	if err != nil {
		return nil, err
	}
	if !r.Exporter.IsValid() {
		return nil, invalid("exporter: an address is required")
	}
	ip := r.Exporter.Unmap()
	now := time.Now().UTC()
	from, to := window(w, now)
	out := &Interfaces{Exporter: ip, From: from, To: to, Now: now, Interfaces: []Interface{}}

	// Each rollup row counts toward its input interface as in and its
	// output interface as out; per interface and minute first, so the
	// 95th percentile is over minutes. The window holds exactly minutes
	// buckets, those with no row being zero: the nearest-rank percentile
	// is the k-th smallest of all of them, which is 0 while k falls among
	// the missing minutes.
	minutes := int64(w / time.Minute)
	k := int64(math.Ceil(0.95 * float64(minutes)))
	p95 := func(col string) string {
		return fmt.Sprintf("if(length(%[1]s) <= %[2]d, toUInt64(0), arraySort(%[1]s)[%[3]d - (%[4]d - length(%[1]s))])",
			col, minutes-k, k, minutes)
	}
	var p params
	ipParam := p.add("IPv6", ip.String())
	var (
		ifIndex           proto.ColUInt32
		inBytes, outBytes proto.ColUInt64
		inP95, outP95     proto.ColUInt64
		name, desc        proto.ColStr
		speed             proto.ColUInt64
	)
	body := fmt.Sprintf("SELECT if_index, in_bytes, out_bytes, %[5]s AS in_p95, %[6]s AS out_p95, "+
		"dictGetOrDefault('%[1]s.interfaces_dict', 'name', tuple(%[4]s, if_index), '') AS name, "+
		"dictGetOrDefault('%[1]s.interfaces_dict', 'description', tuple(%[4]s, if_index), '') AS description, "+
		"dictGetOrDefault('%[1]s.interfaces_dict', 'speed_bps', tuple(%[4]s, if_index), toUInt64(0)) AS speed "+
		"FROM (SELECT if_index, sum(in_b) AS in_bytes, sum(out_b) AS out_bytes, groupArray(in_b) AS ins, groupArray(out_b) AS outs "+
		"FROM (SELECT ts, tupleElement(side, 1) AS if_index, "+
		"sumIf(bytes, tupleElement(side, 2) = 0) AS in_b, sumIf(bytes, tupleElement(side, 2) = 1) AS out_b "+
		"FROM %[1]s.rollup_1m ARRAY JOIN [(in_if, toUInt8(0)), (out_if, toUInt8(1))] AS side "+
		"WHERE ts >= toDateTime(%[2]d, 'UTC') AND ts < toDateTime(%[3]d, 'UTC') AND exporter_ip = %[4]s "+
		"GROUP BY ts, if_index) GROUP BY if_index) "+
		"ORDER BY in_bytes + out_bytes DESC, if_index",
		q.db, from.Unix(), to.Unix(), ipParam, p95("ins"), p95("outs"))
	secs := now.Sub(from).Seconds()
	seen := false
	err = q.rows(ctx, ch.Query{Body: body, Parameters: p.list},
		proto.Results{{Name: "if_index", Data: &ifIndex}, {Name: "in_bytes", Data: &inBytes}, {Name: "out_bytes", Data: &outBytes},
			{Name: "in_p95", Data: &inP95}, {Name: "out_p95", Data: &outP95},
			{Name: "name", Data: &name}, {Name: "description", Data: &desc}, {Name: "speed", Data: &speed}}, func(i int) {
			seen = true
			// ifIndex 0 is no interface: it shows the exporter was seen,
			// and is not listed.
			if ifIndex.Row(i) == 0 {
				return
			}
			out.Interfaces = append(out.Interfaces, Interface{
				IfIndex: uint64(ifIndex.Row(i)), Name: name.Row(i), Description: desc.Row(i), SpeedBps: speed.Row(i),
				InBps: float64(inBytes.Row(i)) * 8 / secs, OutBps: float64(outBytes.Row(i)) * 8 / secs,
				InP95: float64(inP95.Row(i)) * 8 / 60, OutP95: float64(outP95.Row(i)) * 8 / 60,
			})
		})
	if err != nil {
		return nil, fmt.Errorf("query: exporter interfaces: %w", err)
	}
	if !seen {
		return nil, ErrNotFound
	}
	return out, nil
}
