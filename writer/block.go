package writer

import (
	"github.com/ClickHouse/ch-go/proto"

	flowv1 "github.com/jp2195/flowsvc/proto/flow/v1"
)

// flowTypeEnum is flows.ingest.flow_type's type, which an Enum column must
// be told before it can encode names.
const flowTypeEnum = "Enum8('unspecified' = 0, 'netflow_v5' = 1, 'netflow_v9' = 2, 'ipfix' = 3, 'sflow_v5' = 4)"

// block is one insert's worth of rows, held as ClickHouse columns. Rows go
// from a FlowBatch straight into the columns, with no row structs between,
// and the columns keep their capacity across inserts.
type block struct {
	ts, flowStart, flowEnd    proto.ColDateTime64
	collectorID               *proto.ColLowCardinality[string]
	exporterIP                proto.ColIPv6
	domain                    proto.ColUInt32
	flowType                  proto.ColEnum
	bytes, packets            proto.ColUInt64
	samplingRate              proto.ColUInt32
	srcAddr, dstAddr          proto.ColIPv6
	srcPort, dstPort          proto.ColUInt16
	proto_                    proto.ColUInt8
	tcpFlags                  proto.ColUInt16
	ipTos, icmpType, icmpCode proto.ColUInt8
	inIf, outIf, srcAS, dstAS proto.ColUInt32
	nextHop, bgpNextHop       proto.ColIPv6
	srcVlan, dstVlan, etype   proto.ColUInt16
	direction, fwdStatus      proto.ColUInt8
	parseFlags                *proto.ColArr[string]

	input proto.Input
	rows  int
}

func newBlock() *block {
	b := &block{
		collectorID: new(proto.ColStr).LowCardinality(),
		parseFlags:  proto.NewArray(new(proto.ColStr).LowCardinality()),
	}
	for _, c := range []*proto.ColDateTime64{&b.ts, &b.flowStart, &b.flowEnd} {
		c.WithPrecision(proto.PrecisionNano)
	}
	if err := b.flowType.Infer(flowTypeEnum); err != nil {
		panic(err) // a constant that does not parse is a programming error
	}
	b.input = proto.Input{
		{Name: "ts", Data: &b.ts},
		{Name: "flow_start", Data: &b.flowStart},
		{Name: "flow_end", Data: &b.flowEnd},
		{Name: "collector_id", Data: b.collectorID},
		{Name: "exporter_ip", Data: &b.exporterIP},
		{Name: "observation_domain_id", Data: &b.domain},
		{Name: "flow_type", Data: &b.flowType},
		{Name: "bytes", Data: &b.bytes},
		{Name: "packets", Data: &b.packets},
		{Name: "sampling_rate", Data: &b.samplingRate},
		{Name: "src_addr", Data: &b.srcAddr},
		{Name: "dst_addr", Data: &b.dstAddr},
		{Name: "src_port", Data: &b.srcPort},
		{Name: "dst_port", Data: &b.dstPort},
		{Name: "proto", Data: &b.proto_},
		{Name: "tcp_flags", Data: &b.tcpFlags},
		{Name: "ip_tos", Data: &b.ipTos},
		{Name: "icmp_type", Data: &b.icmpType},
		{Name: "icmp_code", Data: &b.icmpCode},
		{Name: "in_if", Data: &b.inIf},
		{Name: "out_if", Data: &b.outIf},
		{Name: "src_as", Data: &b.srcAS},
		{Name: "dst_as", Data: &b.dstAS},
		{Name: "next_hop", Data: &b.nextHop},
		{Name: "bgp_next_hop", Data: &b.bgpNextHop},
		{Name: "src_vlan", Data: &b.srcVlan},
		{Name: "dst_vlan", Data: &b.dstVlan},
		{Name: "etype", Data: &b.etype},
		{Name: "flow_direction", Data: &b.direction},
		{Name: "forwarding_status", Data: &b.fwdStatus},
		{Name: "parse_flags", Data: b.parseFlags},
	}
	return b
}

// reset empties the block, keeping its columns' capacity.
func (b *block) reset() {
	b.input.Reset()
	b.rows = 0
}

var flowTypeNames = [...]string{"unspecified", "netflow_v5", "netflow_v9", "ipfix", "sflow_v5"}

// ip16 reads a flow.v1 address: 16 bytes, or empty for absent (stored ::).
// Anything else -- a producer bug -- is stored as :: rather than shifted
// into the next column.
func ip16(b []byte) proto.IPv6 {
	var a proto.IPv6
	if len(b) == 16 {
		copy(a[:], b)
	}
	return a
}

// clamp keeps the low bits of a uint32 that flow.v1 carries for a column
// ClickHouse stores narrower (a port, a VLAN): the value can only exceed
// the column if the producer is wrong, and truncating is what ClickHouse
// itself would do.
func u16(v uint32) uint16 { return uint16(v) }
func u8(v uint32) uint8   { return uint8(v) }

// add appends every record of a batch.
func (b *block) add(fb *flowv1.FlowBatch) {
	exporter := ip16(fb.ExporterIp)
	for _, r := range fb.Records {
		b.ts.AppendRaw(proto.DateTime64(r.TimeReceivedNs))
		b.flowStart.AppendRaw(proto.DateTime64(r.TimeFlowStartNs))
		b.flowEnd.AppendRaw(proto.DateTime64(r.TimeFlowEndNs))
		b.collectorID.Append(fb.CollectorId)
		b.exporterIP.Append(exporter)
		b.domain.Append(fb.ObservationDomainId)
		ft := int(r.FlowType)
		if ft < 0 || ft >= len(flowTypeNames) {
			ft = 0
		}
		b.flowType.Append(flowTypeNames[ft])
		b.bytes.Append(r.Bytes)
		b.packets.Append(r.Packets)
		b.samplingRate.Append(r.SamplingRate)
		b.srcAddr.Append(ip16(r.SrcAddr))
		b.dstAddr.Append(ip16(r.DstAddr))
		b.srcPort.Append(u16(r.SrcPort))
		b.dstPort.Append(u16(r.DstPort))
		b.proto_.Append(u8(r.Proto))
		b.tcpFlags.Append(u16(r.TcpFlags))
		b.ipTos.Append(u8(r.IpTos))
		b.icmpType.Append(u8(r.IcmpType))
		b.icmpCode.Append(u8(r.IcmpCode))
		b.inIf.Append(r.InIf)
		b.outIf.Append(r.OutIf)
		b.srcAS.Append(r.SrcAs)
		b.dstAS.Append(r.DstAs)
		b.nextHop.Append(ip16(r.NextHop))
		b.bgpNextHop.Append(ip16(r.BgpNextHop))
		b.srcVlan.Append(u16(r.SrcVlan))
		b.dstVlan.Append(u16(r.DstVlan))
		b.etype.Append(u16(r.Etype))
		b.direction.Append(u8(r.FlowDirection))
		b.fwdStatus.Append(u8(r.ForwardingStatus))
		b.parseFlags.Append(r.ParseFlags)
		b.rows++
	}
}
