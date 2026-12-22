package query

import "slices"

// Kind is a dimension's value type on the wire, which decides how filter
// values are parsed and how keys are read back.
type Kind string

const (
	// KindIP values are addresses in plain form: "192.0.2.1", "2001:db8::1".
	// IPv4 is stored v4-mapped and always answered unmapped.
	KindIP Kind = "ip"
	// KindInteger values are unsigned integers.
	KindInteger Kind = "integer"
	// KindString values are strings; "" means unknown.
	KindString Kind = "string"
)

// Dimension is one field a query can split or filter by.
type Dimension struct {
	Name string
	Kind Kind
	// Rollup is true when rollup_1m and rollup_1h carry the dimension, so a
	// query using only such dimensions can be answered from them.
	Rollup bool
	// Description is the dimension's meaning, for GET /v1/dimensions.
	Description string
}

// dimensions is the catalog, in the order GET /v1/dimensions lists it.
// Every name is also the column it reads in flows.raw (and, where Rollup is
// set, in the rollups), so a name never reaches SQL except from this table.
var dimensions = []Dimension{
	{"exporter_ip", KindIP, true, "The exporting device's address."},
	{"in_if", KindInteger, true, "Input interface ifIndex, as exported."},
	{"out_if", KindInteger, true, "Output interface ifIndex, as exported."},
	{"src_as", KindInteger, true, "Source AS: the exporter's when it sent one, else the RIB's origin; 0 when neither knows."},
	{"dst_as", KindInteger, true, "Destination AS, chosen as src_as is."},
	{"proto", KindInteger, true, "IP protocol number."},
	{"src_site", KindString, true, "Site of the source address, from reference data."},
	{"dst_site", KindString, true, "Site of the destination address, from reference data."},
	{"etype", KindInteger, true, "EtherType."},
	{"flow_direction", KindInteger, true, "Where the exporter metered the flow: 0 entering it, or not said; 1 leaving it. A query that splits or filters by this counts a flow reported both ways twice; any other counts it once."},
	{"src_addr", KindIP, false, "Source address."},
	{"dst_addr", KindIP, false, "Destination address."},
	{"src_port", KindInteger, false, "Source port."},
	{"dst_port", KindInteger, false, "Destination port."},
	{"src_role", KindString, false, "Role of the source address, from reference data."},
	{"dst_role", KindString, false, "Role of the destination address, from reference data."},
	{"exporter_name", KindString, false, "The exporter's name, from reference data."},
	{"exporter_site", KindString, false, "The exporter's site, from reference data."},
	{"src_vlan", KindInteger, false, "Source VLAN."},
	{"dst_vlan", KindInteger, false, "Destination VLAN."},
	{"flow_type", KindString, false, "Export protocol: netflow_v5, netflow_v9, ipfix or sflow_v5."},
}

// Dimensions returns the catalog.
func Dimensions() []Dimension { return slices.Clone(dimensions) }

func lookupDimension(name string) (Dimension, bool) {
	for _, d := range dimensions {
		if d.Name == name {
			return d, true
		}
	}
	return Dimension{}, false
}

// expr is the SQL expression that reads the dimension as the type its kind
// is read back in: IPv6, UInt64 or String.
func (d Dimension) expr() string {
	switch d.Kind {
	case KindInteger:
		return "toUInt64(" + d.Name + ")"
	case KindString:
		// CAST, not toString: toString keeps LowCardinality, which a
		// String result column refuses.
		return "CAST(" + d.Name + " AS String)"
	}
	return d.Name
}

// zero is the value an "other" row carries in place of the dimension.
func (d Dimension) zero() string {
	switch d.Kind {
	case KindInteger:
		return "toUInt64(0)"
	case KindString:
		return "''"
	}
	return "toIPv6('::')"
}

// Metric is what a query measures.
type Metric string

const (
	MetricBytes   Metric = "bytes"
	MetricPackets Metric = "packets"
	MetricFlows   Metric = "flows"
	// MetricBPS and MetricPPS are bytes (in bits) and packets per second,
	// averaged over each bucket.
	MetricBPS Metric = "bps"
	MetricPPS Metric = "pps"
)

// Metrics lists the metrics in the order GET /v1/dimensions lists them.
var Metrics = []Metric{MetricBytes, MetricPackets, MetricFlows, MetricBPS, MetricPPS}

// sum is the aggregate the metric is computed from, for a source table.
// raw holds one row per flow; the rollups count flows in a column.
func (m Metric) sum(s Source) string {
	switch m {
	case MetricPackets, MetricPPS:
		return "sum(packets)"
	case MetricFlows:
		if s == SourceRaw {
			return "count()"
		}
		return "sum(flows)"
	}
	return "sum(bytes)"
}

// rate reports whether the metric is a per-second rate, and the factor a
// bucket's sum is multiplied by before dividing by its length.
func (m Metric) rate() (bool, float64) {
	switch m {
	case MetricBPS:
		return true, 8
	case MetricPPS:
		return true, 1
	}
	return false, 1
}

// Bounds are a request's limits: how many dimensions, and the largest and
// default limit.
type Bounds struct {
	MinDims, MaxDims       int
	DefaultLimit, MaxLimit int
}

// RequestBounds maps each query to its bounds, for the API's contract test.
var RequestBounds = map[string]Bounds{
	"TimeseriesRequest": {0, maxTimeseriesDims, DefaultLimit, MaxLimit},
	"TopNRequest":       {1, maxTopNDims, DefaultTopNLimit, MaxTopNLimit},
	"SankeyRequest":     {minSankeyDims, maxSankeyDims, DefaultSankeyLimit, MaxSankeyLimit},
}
