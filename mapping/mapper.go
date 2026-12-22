// Package mapping turns decoded records into flow.v1 records.
//
// decode hands over every protocol in one shape, IPFIX information
// elements, so there is one mapping, written out field by field: no table
// read from configuration, no reflection. Each flow.v1 field names the
// elements it is filled from, in order of preference.
//
// A Mapper writes into a FlowRecord the caller owns and reuses, and
// allocates nothing once that record's slices have grown.
package mapping

import (
	"encoding/binary"
	"net/netip"

	"github.com/jp2195/flowsvc/decode"
	flowv1 "github.com/jp2195/flowsvc/proto/flow/v1"
)

// Parse flags the mapper writes. Each is a token in FlowRecord.parse_flags.
const (
	// FlagSamplingUnknown: no sampling rate was found for the record, so
	// bytes and packets are the exported counts, unscaled.
	FlagSamplingUnknown = "sampling_unknown"
	// FlagSFlowHeaderTruncated and FlagSFlowHeaderUnparsed carry decode's
	// sFlow header flags through.
	FlagSFlowHeaderTruncated = "sflow_header_truncated"
	FlagSFlowHeaderUnparsed  = "sflow_header_unparsed"
	// FlagCounterOverflow: bytes or packets, scaled by the sampling rate,
	// came to more than one flow can carry (maxCount), and is stored as 0.
	FlagCounterOverflow = "counter_overflow"
	// FlagNoByteCount: the record carried no byte count in any element the
	// mapper knows, so its bytes are 0.
	FlagNoByteCount = "no_byte_count"
	// FlagReverse: the record is the other direction of a bidirectional
	// one, which was stored as two.
	FlagReverse = "biflow_reverse"
)

// Flags lists every parse flag, for a series each.
var Flags = []string{FlagSamplingUnknown, FlagSFlowHeaderTruncated, FlagSFlowHeaderUnparsed,
	FlagCounterOverflow, FlagNoByteCount, FlagReverse}

// maxCount is the most bytes or packets one record is believed to carry: 9
// PB, two days of a 400 Gb/s port. Anything above is a broken counter or
// rate, and storing it would swamp every total it falls in, or, near 2^64,
// wrap the total around.
const maxCount = 1 << 53

// Mapper maps records for one goroutine. It holds no state of its own
// beyond the shared Sampling store.
type Mapper struct {
	sampling *Sampling
}

// New returns a Mapper that resolves sampling rates from s.
func New(s *Sampling) *Mapper { return &Mapper{sampling: s} }

// Map writes rec, record i of p received from exporter at receivedNs
// (collector clock, Unix nanoseconds), into out. out is reset first; its
// slices keep their capacity.
func (m *Mapper) Map(out *flowv1.FlowRecord, p *decode.Packet, rec *decode.Record, exporter netip.Addr, receivedNs uint64) {
	reset(out)
	exporter = exporter.Unmap()
	out.FlowType = flowType(p.Protocol)
	out.TimeReceivedNs = receivedNs

	var r reader
	r.index(rec.Fields)

	// Addresses. IPv4 and IPv6 elements are separate; a record carries one
	// family.
	out.SrcAddr = r.addr(out.SrcAddr, ieSrcIPv4, ieSrcIPv6)
	out.DstAddr = r.addr(out.DstAddr, ieDstIPv4, ieDstIPv6)
	out.NextHop = r.addr(out.NextHop, ieNextHopIPv4, ieNextHopIPv6)
	out.BgpNextHop = r.addr(out.BgpNextHop, ieBGPNextHopIPv4, ieBGPNextHopIPv6)

	out.Proto = r.u32(ieProtocolIdentifier)
	out.SrcPort = r.u32(ieSrcPort)
	out.DstPort = r.u32(ieDstPort)
	out.TcpFlags = r.u32(ieTCPControlBits)
	out.IpTos = r.u32(ieIPClassOfService)
	m.icmp(out, &r)

	out.InIf = r.u32(ieIngressInterface)
	out.OutIf = r.u32(ieEgressInterface)
	out.SrcAs = r.u32(ieBGPSrcAS)
	out.DstAs = r.u32(ieBGPDstAS)
	out.SrcVlan = r.first(ieVlanID, ieDot1qVlanID)
	out.DstVlan = r.first(iePostVlanID, iePostDot1qVlanID)
	out.FlowDirection = r.u32(ieFlowDirection)
	out.ForwardingStatus = r.u32(ieForwardingStatus)

	out.Etype = r.u32(ieEthernetType)
	if out.Etype == 0 {
		switch {
		case r.has(ieSrcIPv4) || r.has(ieDstIPv4):
			out.Etype = 0x0800
		case r.has(ieSrcIPv6) || r.has(ieDstIPv6):
			out.Etype = 0x86dd
		}
	}

	out.TimeFlowStartNs, out.TimeFlowEndNs = flowTimes(p, &r)

	// Counters, scaled by the sampling rate: as metered; then of the frame
	// rather than the packet; then a bidirectional record's forward half;
	// then after the exporter's own changes, all that an egress record may
	// have.
	bytes, counted := r.first64(ieOctetDeltaCount, ieOctetTotalCount, ieLayer2OctetDeltaCount, ieLayer2OctetTotalCount,
		ieInitiatorOctets, iePostOctetDeltaCount, iePostOctetTotalCount)
	packets, _ := r.first64(iePacketDeltaCount, iePacketTotalCount, ieInitiatorPackets,
		iePostPacketDeltaCount, iePostPacketTotalCount)
	out.SamplingRate = m.sampling.rate(exporter, p.ObservationDomain, rec)
	if out.SamplingRate == 0 {
		out.ParseFlags = append(out.ParseFlags, FlagSamplingUnknown)
	}
	setCounts(out, bytes, packets)
	if !counted {
		out.ParseFlags = append(out.ParseFlags, FlagNoByteCount)
	}

	if rec.Flags&decode.FlagHeaderTruncated != 0 {
		out.ParseFlags = append(out.ParseFlags, FlagSFlowHeaderTruncated)
	}
	if rec.Flags&decode.FlagHeaderUnparsed != 0 {
		out.ParseFlags = append(out.ParseFlags, FlagSFlowHeaderUnparsed)
	}
}

// bidirectional reports whether fs count a flow's other direction.
func bidirectional(fs []decode.Field) bool {
	for i := range fs {
		if e, id := fs[i].Enterprise, fs[i].ID; e == penReverse || e == 0 && (id == ieResponderOctets || id == ieResponderPackets) {
			return true
		}
	}
	return false
}

// setCounts stores bytes and packets scaled by out's sampling rate, if it is
// known.
func setCounts(out *flowv1.FlowRecord, bytes, packets uint64) {
	rate := uint64(max(out.SamplingRate, 1))
	var ob, op bool
	out.Bytes, ob = scale(bytes, rate)
	out.Packets, op = scale(packets, rate)
	if ob || op {
		out.ParseFlags = append(out.ParseFlags, FlagCounterOverflow)
	}
}

// MapReverse writes the other direction of rec into out and returns true, if
// rec is a bidirectional record whose other direction carried traffic. fwd
// is rec as Map wrote it: out is the same flow with its ends exchanged and
// its own counters.
//
// Two forms are read: the initiator and responder counters of Cisco ASA and
// others, and the reverse elements of RFC 5103.
func (m *Mapper) MapReverse(out, fwd *flowv1.FlowRecord, rec *decode.Record) bool {
	if !bidirectional(rec.Fields) {
		return false
	}
	r := reader{fs: rec.Fields}
	bytes, ok := r.reverse64(ieOctetDeltaCount, ieOctetTotalCount)
	packets, okp := r.reverse64(iePacketDeltaCount, iePacketTotalCount)
	if !ok && !okp && !r.has(ieOctetDeltaCount) && !r.has(ieOctetTotalCount) {
		bytes, _ = r.first64(ieResponderOctets)
		packets, _ = r.first64(ieResponderPackets)
	}
	if bytes == 0 && packets == 0 {
		return false
	}
	reset(out)
	out.FlowType, out.TimeReceivedNs = fwd.FlowType, fwd.TimeReceivedNs
	out.TimeFlowStartNs, out.TimeFlowEndNs = fwd.TimeFlowStartNs, fwd.TimeFlowEndNs
	out.SrcAddr, out.DstAddr = append(out.SrcAddr, fwd.DstAddr...), append(out.DstAddr, fwd.SrcAddr...)
	out.SrcPort, out.DstPort = fwd.DstPort, fwd.SrcPort
	out.InIf, out.OutIf = fwd.OutIf, fwd.InIf
	out.SrcAs, out.DstAs = fwd.DstAs, fwd.SrcAs
	out.SrcVlan, out.DstVlan = fwd.DstVlan, fwd.SrcVlan
	out.Proto, out.IpTos, out.Etype = fwd.Proto, fwd.IpTos, fwd.Etype
	out.FlowDirection, out.ForwardingStatus = fwd.FlowDirection, fwd.ForwardingStatus
	out.SamplingRate = fwd.SamplingRate
	out.ParseFlags = append(out.ParseFlags, FlagReverse)
	if out.SamplingRate == 0 {
		out.ParseFlags = append(out.ParseFlags, FlagSamplingUnknown)
	}
	setCounts(out, bytes, packets)
	return true
}

// icmp fills ICMP type and code from, in order: the combined type-and-code
// element for the record's family, the separate type and code elements,
// or -- the NetFlow v5 and v9 convention for exporters with neither -- the
// destination port, which then holds type<<8 | code and is cleared.
func (m *Mapper) icmp(out *flowv1.FlowRecord, r *reader) {
	if out.Proto != 1 && out.Proto != 58 {
		return
	}
	combined, typ, code := ieICMPTypeCodeIPv4, ieICMPTypeIPv4, ieICMPCodeIPv4
	if out.Proto == 58 {
		combined, typ, code = ieICMPTypeCodeIPv6, ieICMPTypeIPv6, ieICMPCodeIPv6
	}
	switch {
	case r.has(combined):
		v := r.u32(combined)
		out.IcmpType, out.IcmpCode = v>>8&0xff, v&0xff
	case r.has(typ) || r.has(code):
		out.IcmpType, out.IcmpCode = r.u32(typ), r.u32(code)
	case out.DstPort != 0:
		out.IcmpType, out.IcmpCode = out.DstPort>>8&0xff, out.DstPort&0xff
		out.DstPort = 0
	}
}

func flowType(p decode.Protocol) flowv1.FlowType {
	switch p {
	case decode.ProtocolNetFlowV5:
		return flowv1.FlowType_FLOW_TYPE_NETFLOW_V5
	case decode.ProtocolNetFlowV9:
		return flowv1.FlowType_FLOW_TYPE_NETFLOW_V9
	case decode.ProtocolIPFIX:
		return flowv1.FlowType_FLOW_TYPE_IPFIX
	case decode.ProtocolSFlowV5:
		return flowv1.FlowType_FLOW_TYPE_SFLOW_V5
	}
	return flowv1.FlowType_FLOW_TYPE_UNSPECIFIED
}

// reset zeroes out while keeping the capacity of its slices, so a reused
// record stops allocating once it has seen its widest input.
func reset(out *flowv1.FlowRecord) {
	src, dst, nh, bnh, flags := out.SrcAddr[:0], out.DstAddr[:0], out.NextHop[:0], out.BgpNextHop[:0], out.ParseFlags[:0]
	// The generated struct carries protobuf's internal state alongside the
	// fields; resetting each field leaves that state alone.
	out.FlowType = 0
	out.TimeFlowStartNs, out.TimeFlowEndNs, out.TimeReceivedNs = 0, 0, 0
	out.Bytes, out.Packets, out.SamplingRate = 0, 0, 0
	out.SrcAddr, out.DstAddr, out.NextHop, out.BgpNextHop = src, dst, nh, bnh
	out.SrcPort, out.DstPort, out.Proto = 0, 0, 0
	out.TcpFlags, out.IpTos, out.IcmpType, out.IcmpCode = 0, 0, 0, 0
	out.InIf, out.OutIf, out.SrcAs, out.DstAs = 0, 0, 0, 0
	out.SrcVlan, out.DstVlan, out.Etype, out.FlowDirection, out.ForwardingStatus = 0, 0, 0, 0, 0
	out.ParseFlags = flags
}

// scale multiplies n by rate, at least 1. More than maxCount is not
// believed: it is 0, and reported.
func scale(n, rate uint64) (uint64, bool) {
	if n > maxCount/rate {
		return 0, true
	}
	return n * rate, false
}

// unsigned reads an exported unsigned integer of 1 to 8 bytes (IPFIX
// reduced-size encoding allows any width up to the element's own).
func unsigned(v []byte) (uint64, bool) {
	if len(v) == 0 || len(v) > 8 {
		return 0, false
	}
	var n uint64
	for _, b := range v {
		n = n<<8 | uint64(b)
	}
	return n, true
}

// v4Mapped is the ::ffff:0:0/96 prefix an IPv4 address takes in a 16-byte
// field.
var v4Mapped = [12]byte{10: 0xff, 11: 0xff}

// reader looks fields up by IANA element ID. A record has tens of fields,
// so a linear scan per lookup is cheaper than building any index; index
// only drops enterprise-specific elements, which the mapper never reads.
type reader struct {
	fs []decode.Field
}

func (r *reader) index(fs []decode.Field) { r.fs = fs }

func (r *reader) get(id uint16) ([]byte, bool) {
	for i := range r.fs {
		if r.fs[i].ID == id && r.fs[i].Enterprise == 0 {
			return r.fs[i].Value, true
		}
	}
	return nil, false
}

func (r *reader) has(id uint16) bool {
	_, ok := r.get(id)
	return ok
}

func (r *reader) u64(id uint16) (uint64, bool) {
	v, ok := r.get(id)
	if !ok {
		return 0, false
	}
	return unsigned(v)
}

// u32 reads an element that flow.v1 holds as uint32. A wider value keeps its
// low 32 bits, which is what an exporter sending an 8-byte ifIndex or AS
// means.
func (r *reader) u32(id uint16) uint32 {
	v, _ := r.u64(id)
	return uint32(v)
}

func (r *reader) first(ids ...uint16) uint32 {
	for _, id := range ids {
		if v, ok := r.u64(id); ok {
			return uint32(v)
		}
	}
	return 0
}

func (r *reader) first64(ids ...uint16) (uint64, bool) {
	for _, id := range ids {
		if v, ok := r.u64(id); ok {
			return v, true
		}
	}
	return 0, false
}

// reverse64 is first64 over RFC 5103's reverse elements.
func (r *reader) reverse64(ids ...uint16) (uint64, bool) {
	for _, id := range ids {
		for i := range r.fs {
			if r.fs[i].ID == id && r.fs[i].Enterprise == penReverse {
				return unsigned(r.fs[i].Value)
			}
		}
	}
	return 0, false
}

// addr appends the record's address for v4 or v6 to dst in flow.v1's
// 16-byte form, or leaves dst empty if the record has neither, or only an
// all-zero one (exporters fill absent next hops with zeros).
func (r *reader) addr(dst []byte, v4, v6 uint16) []byte {
	if v, ok := r.get(v4); ok && len(v) == 4 && binary.BigEndian.Uint32(v) != 0 {
		return append(append(dst, v4Mapped[:]...), v...)
	}
	if v, ok := r.get(v6); ok && len(v) == 16 && !allZero(v) {
		return append(dst, v...)
	}
	return dst
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}
