package mapping

import (
	"encoding/binary"
	"net/netip"
	"slices"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/jp2195/flowsvc/decode"
	flowv1 "github.com/jp2195/flowsvc/proto/flow/v1"
)

// Addresses and AS numbers come from the documentation ranges (RFC 5737,
// RFC 3849, RFC 5398).

var exporter = netip.MustParseAddr("192.0.2.1")

const received = uint64(1_764_513_600_500_000_000)

func f(id uint16, v []byte) decode.Field { return decode.Field{ID: id, Value: v} }
func u8(id uint16, v uint8) decode.Field { return f(id, []byte{v}) }
func u16(id uint16, v uint16) decode.Field {
	return f(id, binary.BigEndian.AppendUint16(nil, v))
}
func u32(id uint16, v uint32) decode.Field {
	return f(id, binary.BigEndian.AppendUint32(nil, v))
}
func u64(id uint16, v uint64) decode.Field {
	return f(id, binary.BigEndian.AppendUint64(nil, v))
}
func ip(id uint16, s string) decode.Field {
	a := netip.MustParseAddr(s)
	return f(id, a.AsSlice())
}

// mapped is the 16-byte form flow.v1 carries.
func mapped(s string) []byte {
	a := netip.MustParseAddr(s).As16()
	return a[:]
}

// ntp builds a 64-bit NTP timestamp from Unix seconds and nanoseconds.
func ntp(unixSecs, nanos uint64) uint64 {
	return (unixSecs+ntpEpochOffset)<<32 | (nanos<<32+999_999_999)/1_000_000_000
}

func TestMap(t *testing.T) {
	const exportSecs = 1_764_513_600
	v5Packet := &decode.Packet{Protocol: decode.ProtocolNetFlowV5,
		ExportSecs: exportSecs, ExportNsecs: 250_000_000, SysUptimeMs: 3_600_000}

	for _, tc := range []struct {
		name   string
		packet *decode.Packet
		fields []decode.Field
		flags  decode.Flag
		want   *flowv1.FlowRecord
	}{
		{
			name:   "NetFlow v5 record, sampled 1 in 100",
			packet: v5Packet,
			fields: []decode.Field{
				ip(ieSrcIPv4, "198.51.100.7"), ip(ieDstIPv4, "203.0.113.9"), ip(ieNextHopIPv4, "192.0.2.254"),
				u16(ieIngressInterface, 10), u16(ieEgressInterface, 20),
				u32(iePacketDeltaCount, 3), u32(ieOctetDeltaCount, 4500),
				// Started 10 s and ended 1 s before the datagram was sent.
				u32(ieFlowStartSysUpTime, 3_590_000), u32(ieFlowEndSysUpTime, 3_599_000),
				u16(ieSrcPort, 51515), u16(ieDstPort, 443),
				u8(ieTCPControlBits, 0x1b), u8(ieProtocolIdentifier, 6), u8(ieIPClassOfService, 0x28),
				u16(ieBGPSrcAS, 64496), u16(ieBGPDstAS, 64511),
				u32(ieSamplingInterval, 100),
			},
			want: &flowv1.FlowRecord{
				FlowType:        flowv1.FlowType_FLOW_TYPE_NETFLOW_V5,
				TimeFlowStartNs: exportSecs*1e9 + 250_000_000 - 10e9,
				TimeFlowEndNs:   exportSecs*1e9 + 250_000_000 - 1e9,
				TimeReceivedNs:  received,
				Bytes:           450_000, Packets: 300, SamplingRate: 100,
				SrcAddr: mapped("::ffff:198.51.100.7"), DstAddr: mapped("::ffff:203.0.113.9"),
				NextHop: mapped("::ffff:192.0.2.254"),
				SrcPort: 51515, DstPort: 443, Proto: 6, TcpFlags: 0x1b, IpTos: 0x28,
				InIf: 10, OutIf: 20, SrcAs: 64496, DstAs: 64511,
				Etype: 0x0800, // derived from the IPv4 addresses
			},
		},
		{
			name: "NetFlow v9 uptimes across the 32-bit wrap",
			// The exporter's uptime counter wrapped 5 s ago; the flow ran
			// from 20 s to 2 s before the datagram, straddling the wrap.
			packet: &decode.Packet{Protocol: decode.ProtocolNetFlowV9, ExportSecs: exportSecs, SysUptimeMs: 5_000},
			fields: []decode.Field{
				u32(ieFlowStartSysUpTime, 1<<32-15_000), u32(ieFlowEndSysUpTime, 3_000),
				u32(ieSamplingInterval, 1),
			},
			want: &flowv1.FlowRecord{
				FlowType:        flowv1.FlowType_FLOW_TYPE_NETFLOW_V9,
				TimeFlowStartNs: exportSecs*1e9 - 20e9, TimeFlowEndNs: exportSecs*1e9 - 2e9,
				TimeReceivedNs: received, SamplingRate: 1,
			},
		},
		{
			name:   "IPFIX: IPv6, millisecond times, reduced-size counters, enterprise element ignored",
			packet: &decode.Packet{Protocol: decode.ProtocolIPFIX, ExportSecs: exportSecs},
			fields: []decode.Field{
				ip(ieSrcIPv6, "2001:db8::1"), ip(ieDstIPv6, "2001:db8::2"),
				ip(ieNextHopIPv6, "::"), // all zero: absent
				u64(ieFlowStartMillis, exportSecs*1000-5000), u64(ieFlowEndMillis, exportSecs*1000-100),
				// An enterprise element numbered like octetDeltaCount, ahead
				// of the real one, must not be read as it.
				{Enterprise: 32473, ID: ieOctetDeltaCount, Value: []byte{0xff, 0xff, 0xff, 0xff}},
				u16(ieOctetDeltaCount, 1500), u8(iePacketDeltaCount, 1),
				u8(ieProtocolIdentifier, 17), u16(ieSrcPort, 5353), u16(ieDstPort, 53),
				u16(ieVlanID, 100), u16(ieDot1qVlanID, 999), // vlanId wins
				u16(iePostDot1qVlanID, 200),
				u8(ieFlowDirection, 1), u8(ieForwardingStatus, 0x40),
				u32(ieSamplingInterval, 1),
			},
			want: &flowv1.FlowRecord{
				FlowType:        flowv1.FlowType_FLOW_TYPE_IPFIX,
				TimeFlowStartNs: exportSecs*1e9 - 5e9, TimeFlowEndNs: exportSecs*1e9 - 1e8,
				TimeReceivedNs: received, Bytes: 1500, Packets: 1, SamplingRate: 1,
				SrcAddr: mapped("2001:db8::1"), DstAddr: mapped("2001:db8::2"),
				Proto: 17, SrcPort: 5353, DstPort: 53, SrcVlan: 100, DstVlan: 200,
				Etype: 0x86dd, FlowDirection: 1, ForwardingStatus: 0x40,
			},
		},
		{
			name:   "IPFIX NTP nanosecond and microsecond times",
			packet: &decode.Packet{Protocol: decode.ProtocolIPFIX, ExportSecs: exportSecs},
			fields: []decode.Field{
				u64(ieFlowStartNanos, ntp(exportSecs-3, 123_456_789)),
				u64(ieFlowEndMicros, ntp(exportSecs-1, 500_000_000)),
				u32(ieSamplingInterval, 1),
			},
			want: &flowv1.FlowRecord{
				FlowType:        flowv1.FlowType_FLOW_TYPE_IPFIX,
				TimeFlowStartNs: (exportSecs-3)*1e9 + 123_456_789,
				TimeFlowEndNs:   (exportSecs-1)*1e9 + 500_000_000,
				TimeReceivedNs:  received, SamplingRate: 1,
			},
		},
		{
			name:   "IPFIX delta microseconds before export",
			packet: &decode.Packet{Protocol: decode.ProtocolIPFIX, ExportSecs: exportSecs},
			fields: []decode.Field{
				u32(ieFlowStartDeltaMicros, 4_000_000), u32(ieFlowEndDeltaMicros, 250),
				u32(ieSamplingInterval, 1),
			},
			want: &flowv1.FlowRecord{
				FlowType:        flowv1.FlowType_FLOW_TYPE_IPFIX,
				TimeFlowStartNs: exportSecs*1e9 - 4e9, TimeFlowEndNs: exportSecs*1e9 - 250_000,
				TimeReceivedNs: received, SamplingRate: 1,
			},
		},
		{
			name:   "IPFIX uptimes placed by systemInitTimeMilliseconds",
			packet: &decode.Packet{Protocol: decode.ProtocolIPFIX, ExportSecs: exportSecs},
			fields: []decode.Field{
				u64(ieSystemInitTimeMillis, (exportSecs-86400)*1000),
				u32(ieFlowStartSysUpTime, 1000), u32(ieFlowEndSysUpTime, 2000),
				u32(ieSamplingInterval, 1),
			},
			want: &flowv1.FlowRecord{
				FlowType:        flowv1.FlowType_FLOW_TYPE_IPFIX,
				TimeFlowStartNs: (exportSecs-86400)*1e9 + 1e9, TimeFlowEndNs: (exportSecs-86400)*1e9 + 2e9,
				TimeReceivedNs: received, SamplingRate: 1,
			},
		},
		{
			name:   "sFlow sample, truncated header",
			packet: &decode.Packet{Protocol: decode.ProtocolSFlowV5, SysUptimeMs: 1000},
			flags:  decode.FlagHeaderTruncated,
			fields: []decode.Field{
				u32(ieSamplingInterval, 512), u32(iePacketDeltaCount, 1), u32(ieOctetDeltaCount, 1518),
				u32(ieIngressInterface, 10), u32(ieEgressInterface, 20),
				u16(ieDot1qVlanID, 100), u16(ieEthernetType, 0x0800),
				ip(ieSrcIPv4, "198.51.100.7"), ip(ieDstIPv4, "203.0.113.9"),
				u8(ieProtocolIdentifier, 6),
			},
			want: &flowv1.FlowRecord{
				FlowType:       flowv1.FlowType_FLOW_TYPE_SFLOW_V5,
				TimeReceivedNs: received, Bytes: 1518 * 512, Packets: 512, SamplingRate: 512,
				SrcAddr: mapped("::ffff:198.51.100.7"), DstAddr: mapped("::ffff:203.0.113.9"),
				Proto: 6, InIf: 10, OutIf: 20, SrcVlan: 100, Etype: 0x0800,
				ParseFlags: []string{FlagSFlowHeaderTruncated},
			},
		},
		{
			name:   "ICMP from the combined type-and-code element",
			packet: v5Packet,
			fields: []decode.Field{u8(ieProtocolIdentifier, 1), u16(ieICMPTypeCodeIPv4, 3<<8|4), u32(ieSamplingInterval, 1)},
			want: &flowv1.FlowRecord{FlowType: flowv1.FlowType_FLOW_TYPE_NETFLOW_V5, TimeReceivedNs: received,
				SamplingRate: 1, Proto: 1, IcmpType: 3, IcmpCode: 4},
		},
		{
			name:   "ICMP in the destination port (NetFlow convention), port cleared",
			packet: v5Packet,
			fields: []decode.Field{u8(ieProtocolIdentifier, 1), u16(ieSrcPort, 0), u16(ieDstPort, 11<<8|0), u32(ieSamplingInterval, 1)},
			want: &flowv1.FlowRecord{FlowType: flowv1.FlowType_FLOW_TYPE_NETFLOW_V5, TimeReceivedNs: received,
				SamplingRate: 1, Proto: 1, IcmpType: 11, IcmpCode: 0},
		},
		{
			name:   "ICMPv6 from separate type and code elements",
			packet: &decode.Packet{Protocol: decode.ProtocolIPFIX},
			fields: []decode.Field{u8(ieProtocolIdentifier, 58), u8(ieICMPTypeIPv6, 135), u8(ieICMPCodeIPv6, 0), u32(ieSamplingInterval, 1)},
			want: &flowv1.FlowRecord{FlowType: flowv1.FlowType_FLOW_TYPE_IPFIX, TimeReceivedNs: received,
				SamplingRate: 1, Proto: 58, IcmpType: 135},
		},
		{
			name:   "no sampling rate anywhere: unscaled and flagged",
			packet: &decode.Packet{Protocol: decode.ProtocolNetFlowV9},
			fields: []decode.Field{u32(ieOctetDeltaCount, 1000), u32(iePacketDeltaCount, 2)},
			want: &flowv1.FlowRecord{FlowType: flowv1.FlowType_FLOW_TYPE_NETFLOW_V9, TimeReceivedNs: received,
				Bytes: 1000, Packets: 2, ParseFlags: []string{FlagSamplingUnknown}},
		},
		{
			name:   "more than one flow can carry is not counted, and is flagged",
			packet: &decode.Packet{Protocol: decode.ProtocolIPFIX},
			fields: []decode.Field{u64(ieOctetDeltaCount, 1<<62), u32(ieSamplingInterval, 8)},
			want: &flowv1.FlowRecord{FlowType: flowv1.FlowType_FLOW_TYPE_IPFIX, TimeReceivedNs: received,
				SamplingRate: 8, ParseFlags: []string{FlagCounterOverflow}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := New(NewSampling(nil))
			var got flowv1.FlowRecord
			// Most cases are about something else than the counters.
			fields := append([]decode.Field{u32(ieOctetDeltaCount, 0)}, tc.fields...)
			if slices.ContainsFunc(tc.fields, func(f decode.Field) bool { return f.ID == ieOctetDeltaCount }) {
				fields = tc.fields
			}
			m.Map(&got, tc.packet, &decode.Record{Fields: fields, Flags: tc.flags}, exporter, received)
			if !proto.Equal(&got, tc.want) {
				t.Errorf("got  %v\nwant %v", &got, tc.want)
			}
		})
	}
}

// TestMapResetsReusedRecord: mapping a sparse record into one that held a
// full record leaves nothing of the first behind.
func TestMapResetsReusedRecord(t *testing.T) {
	m := New(NewSampling(nil))
	p := &decode.Packet{Protocol: decode.ProtocolIPFIX}
	var out flowv1.FlowRecord
	m.Map(&out, p, &decode.Record{Flags: decode.FlagHeaderUnparsed, Fields: []decode.Field{
		ip(ieSrcIPv6, "2001:db8::1"), ip(ieDstIPv6, "2001:db8::2"), ip(ieNextHopIPv4, "192.0.2.254"),
		ip(ieBGPNextHopIPv4, "192.0.2.253"), u32(ieOctetDeltaCount, 1), u16(ieSrcPort, 1),
	}}, exporter, received)
	m.Map(&out, p, &decode.Record{Fields: []decode.Field{u32(ieSamplingInterval, 1), u32(ieOctetDeltaCount, 0)}}, exporter, received)
	want := &flowv1.FlowRecord{FlowType: flowv1.FlowType_FLOW_TYPE_IPFIX, TimeReceivedNs: received, SamplingRate: 1}
	if !proto.Equal(&out, want) {
		t.Errorf("after reuse: %v", &out)
	}
}

func TestSamplingPrecedence(t *testing.T) {
	other := netip.MustParseAddr("192.0.2.2")
	s := NewSampling(map[netip.Addr]uint32{other: 4096})
	// A NetFlow v9 exporter announces sampler 7 at 1 in 200, and an
	// exporter-wide rate of 1 in 50 for domain 1.
	s.Learn(exporter, 1, []decode.OptionsRecord{
		{Scopes: []decode.Field{u16(ieFlowSamplerID, 7)}, Options: []decode.Field{u32(ieSamplerRandomInterval, 200)}},
		{Scopes: []decode.Field{u32(1, 0)}, Options: []decode.Field{u32(ieSamplingInterval, 50)}},
	})
	// An IPFIX exporter selects 1 packet and skips 999: 1 in 1000.
	s.Learn(exporter, 2, []decode.OptionsRecord{
		{Scopes: []decode.Field{u32(ieSelectorID, 3)},
			Options: []decode.Field{u32(ieSamplingPacketInterval, 1), u32(ieSamplingPacketSpace, 999)}},
	})
	m := New(s)
	for _, tc := range []struct {
		name     string
		exporter netip.Addr
		domain   uint32
		fields   []decode.Field
		want     uint32
	}{
		{"configured rate wins over the record's", other, 1, []decode.Field{u32(ieSamplingInterval, 10)}, 4096},
		{"the record's own rate", exporter, 1, []decode.Field{u32(ieSamplingInterval, 10), u16(ieFlowSamplerID, 7)}, 10},
		{"learned for the named sampler", exporter, 1, []decode.Field{u16(ieFlowSamplerID, 7)}, 200},
		{"exporter-wide for the domain", exporter, 1, nil, 50},
		{"an unknown sampler falls back to exporter-wide", exporter, 1, []decode.Field{u16(ieFlowSamplerID, 8)}, 50},
		{"packet interval and space", exporter, 2, []decode.Field{u32(ieSelectorID, 3)}, 1000},
		{"another domain learned nothing", exporter, 9, nil, 0},
		{"IPv4-mapped exporter address matches", netip.AddrFrom16(other.As16()), 1, nil, 4096},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out flowv1.FlowRecord
			m.Map(&out, &decode.Packet{Protocol: decode.ProtocolNetFlowV9, ObservationDomain: tc.domain},
				&decode.Record{Fields: tc.fields}, tc.exporter, received)
			if out.SamplingRate != tc.want {
				t.Errorf("rate = %d, want %d", out.SamplingRate, tc.want)
			}
			if unknown := slices.Contains(out.ParseFlags, FlagSamplingUnknown); unknown != (tc.want == 0) {
				t.Errorf("sampling_unknown flag = %v with rate %d", unknown, tc.want)
			}
		})
	}
}

// TestSamplingAcrossDomains: IOS XE 17 sends its sampler table in one
// observation domain (6) and the flows naming the sampler in another (256),
// as captured from a Catalyst 8000v. A named sampler's rate is found across
// domains; one learned in the record's own domain still wins.
func TestSamplingAcrossDomains(t *testing.T) {
	s := NewSampling(nil)
	now := time.Date(2026, 12, 21, 17, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	other := netip.MustParseAddr("192.0.2.2")
	// Domain 1 also names a sampler 2, at another rate, before domain 6
	// announces its own: across domains the latest announcement counts.
	s.Learn(exporter, 1, []decode.OptionsRecord{
		{Scopes: []decode.Field{u16(ieFlowSamplerID, 2)}, Options: []decode.Field{u32(ieSamplerRandomInterval, 100)}},
		{Scopes: []decode.Field{u32(1, 0)}, Options: []decode.Field{u32(ieSamplingInterval, 50)}},
	})
	now = now.Add(time.Second)
	s.Learn(exporter, 6, []decode.OptionsRecord{{
		Scopes:  []decode.Field{{ID: ieFlowSamplerID, Value: []byte{2}}},
		Options: []decode.Field{{ID: 84, Value: []byte("FLOWSVC\x00")}, {ID: 49, Value: []byte{2}}, u32(ieSamplerRandomInterval, 2)},
	}})
	m := New(s)
	rate := func(exp netip.Addr, domain uint32, fields ...decode.Field) uint32 {
		var out flowv1.FlowRecord
		m.Map(&out, &decode.Packet{Protocol: decode.ProtocolIPFIX, ObservationDomain: domain},
			&decode.Record{Fields: fields}, exp, received)
		return out.SamplingRate
	}
	for _, tc := range []struct {
		name     string
		exporter netip.Addr
		domain   uint32
		fields   []decode.Field
		want     uint32
	}{
		{"sampler table in another domain", exporter, 256, []decode.Field{{ID: ieFlowSamplerID, Value: []byte{2}}}, 2},
		{"the record's own domain wins", exporter, 1, []decode.Field{u16(ieFlowSamplerID, 2)}, 100},
		{"a named sampler beats the domain's exporter-wide rate", exporter, 1, []decode.Field{u16(ieFlowSamplerID, 9)}, 50},
		{"no sampler named, no exporter-wide rate in this domain", exporter, 256, nil, 0},
		{"another exporter's sampler is not borrowed", other, 256, []decode.Field{u16(ieFlowSamplerID, 2)}, 0},
	} {
		if got := rate(tc.exporter, tc.domain, tc.fields...); got != tc.want {
			t.Errorf("%s: rate = %d, want %d", tc.name, got, tc.want)
		}
	}
	// A sampler's cross-domain rate expires with the rates it came from.
	now = now.Add(time.Hour)
	s.Learn(exporter, 1, []decode.OptionsRecord{{Scopes: []decode.Field{u16(ieFlowSamplerID, 2)}, Options: []decode.Field{u32(ieSamplerRandomInterval, 100)}}})
	s.Expire(now.Add(-time.Minute))
	if got := rate(exporter, 256, decode.Field{ID: ieFlowSamplerID, Value: []byte{2}}); got != 100 {
		t.Errorf("after domain 6's rate expired: %d, want domain 1's 100, still fresh", got)
	}
	s.Expire(now.Add(time.Minute))
	if got := rate(exporter, 256, decode.Field{ID: ieFlowSamplerID, Value: []byte{2}}); got != 0 {
		t.Errorf("after every rate expired: %d, want 0", got)
	}
}

func TestSamplingLearnIsBounded(t *testing.T) {
	s := NewSamplingWithLimits(nil, SamplingLimits{Total: 5, PerExporter: 3})
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	s.now = func() time.Time { return now }
	other := netip.MustParseAddr("192.0.2.2")
	opts := func(ids ...uint32) []decode.OptionsRecord {
		var o []decode.OptionsRecord
		for _, id := range ids {
			o = append(o, decode.OptionsRecord{Scopes: []decode.Field{u32(ieSelectorID, id)},
				Options: []decode.Field{u32(ieSamplingInterval, 10)}})
		}
		return o
	}
	// One sender cannot take more than its share.
	if d := s.Learn(exporter, 0, opts(1, 2, 3, 4)); d != 1 {
		t.Errorf("4 rates from one exporter with a per-exporter limit of 3: dropped = %d, want 1", d)
	}
	// So another exporter still learns, up to the total.
	if d := s.Learn(other, 0, opts(1, 2, 3)); d != 1 {
		t.Errorf("3 more with a total of 5: dropped = %d, want 1", d)
	}
	// Refreshing a known rate at the limits always works.
	now = now.Add(time.Hour)
	if d := s.Learn(exporter, 0, opts(1)); d != 0 {
		t.Errorf("refresh at the limit: dropped = %d, want 0", d)
	}
	// Expiry frees the stale ones, and their exporters can learn again.
	if n := s.Expire(now.Add(-time.Minute)); n != 4 {
		t.Errorf("Expire forgot %d, want 4", n)
	}
	if d := s.Learn(other, 0, opts(7, 8, 9)); d != 0 || s.Len() != 4 {
		t.Errorf("after expiry: dropped = %d, Len = %d; want 0, 4", d, s.Len())
	}
}

// TestCounters: bytes and packets come from whichever element an exporter
// counts them in, and a record with none says so.
func TestCounters(t *testing.T) {
	p := &decode.Packet{Protocol: decode.ProtocolIPFIX}
	m := New(NewSampling(map[netip.Addr]uint32{exporter: 10}))
	for _, tc := range []struct {
		name           string
		fields         []decode.Field
		bytes, packets uint64
		flags          []string
	}{
		{"deltas", []decode.Field{u32(iePostOctetDeltaCount, 90), u32(ieOctetDeltaCount, 100), u32(iePacketDeltaCount, 1)}, 1000, 10, nil},
		{"totals", []decode.Field{u64(ieOctetTotalCount, 100), u64(iePacketTotalCount, 1)}, 1000, 10, nil},
		{"egress counts", []decode.Field{u32(iePostOctetDeltaCount, 100), u32(iePostPacketDeltaCount, 1)}, 1000, 10, nil},
		{"layer 2 counts", []decode.Field{u64(ieLayer2OctetDeltaCount, 100), u64(iePacketDeltaCount, 1)}, 1000, 10, nil},
		{"initiator counts", []decode.Field{u64(ieInitiatorOctets, 100), u64(ieInitiatorPackets, 1), u64(ieResponderOctets, 7)}, 1000, 10, nil},
		{"none", []decode.Field{u32(iePacketDeltaCount, 1)}, 0, 10, []string{FlagNoByteCount}},
		{"the most one flow carries", []decode.Field{u64(ieOctetDeltaCount, maxCount/10)}, maxCount / 10 * 10, 0, nil},
		{"one more", []decode.Field{u64(ieOctetDeltaCount, maxCount/10+1), u64(iePacketDeltaCount, 1)}, 0, 10, []string{FlagCounterOverflow}},
	} {
		var got flowv1.FlowRecord
		m.Map(&got, p, &decode.Record{Fields: tc.fields}, exporter, received)
		if got.Bytes != tc.bytes || got.Packets != tc.packets || !slices.Equal(got.ParseFlags, tc.flags) {
			t.Errorf("%s: %d bytes, %d packets, flags %v; want %d, %d, %v",
				tc.name, got.Bytes, got.Packets, got.ParseFlags, tc.bytes, tc.packets, tc.flags)
		}
	}
}

func TestMapReverse(t *testing.T) {
	p := &decode.Packet{Protocol: decode.ProtocolIPFIX}
	m := New(NewSampling(map[netip.Addr]uint32{exporter: 2}))
	ends := []decode.Field{
		ip(ieSrcIPv4, "198.51.100.7"), ip(ieDstIPv4, "203.0.113.9"), u16(ieSrcPort, 50000), u16(ieDstPort, 443),
		u8(ieProtocolIdentifier, 6), u32(ieIngressInterface, 1), u32(ieEgressInterface, 2),
	}
	rev := func(f decode.Field) decode.Field { f.Enterprise = penReverse; return f }
	want := &flowv1.FlowRecord{
		FlowType: flowv1.FlowType_FLOW_TYPE_IPFIX, TimeReceivedNs: received,
		SrcAddr: mapped("::ffff:203.0.113.9"), DstAddr: mapped("::ffff:198.51.100.7"), SrcPort: 443, DstPort: 50000,
		Proto: 6, InIf: 2, OutIf: 1, Etype: 0x0800, SamplingRate: 2, Bytes: 9000, Packets: 8, ParseFlags: []string{FlagReverse},
	}
	for _, tc := range []struct {
		name   string
		counts []decode.Field
		want   *flowv1.FlowRecord
	}{
		{"initiator and responder", []decode.Field{u64(ieInitiatorOctets, 100), u64(ieResponderOctets, 4500), u64(ieInitiatorPackets, 1), u64(ieResponderPackets, 4)}, want},
		{"RFC 5103", []decode.Field{u64(ieOctetDeltaCount, 100), rev(u64(ieOctetDeltaCount, 4500)), rev(u64(iePacketDeltaCount, 4))}, want},
		{"nothing sent back", []decode.Field{u64(ieInitiatorOctets, 100), u64(ieResponderOctets, 0)}, nil},
		{"one direction", []decode.Field{u64(ieOctetDeltaCount, 100)}, nil},
		// The record counts one way in the usual elements, which would make
		// a responder count beside them ambiguous.
		{"both kinds of counter", []decode.Field{u64(ieOctetDeltaCount, 100), u64(ieResponderOctets, 4500)}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &decode.Record{Fields: append(slices.Clone(ends), tc.counts...)}
			var fwd flowv1.FlowRecord
			m.Map(&fwd, p, rec, exporter, received)
			if fwd.Bytes != 200 {
				t.Errorf("forward bytes = %d, want 200", fwd.Bytes)
			}
			// Reused, as the pipeline does: nothing of the last flow stays.
			got := flowv1.FlowRecord{NextHop: []byte{1}, TcpFlags: 2, IcmpType: 3}
			ok := m.MapReverse(&got, &fwd, rec)
			if ok != (tc.want != nil) {
				t.Fatalf("MapReverse = %v", ok)
			}
			if ok && !proto.Equal(&got, tc.want) {
				t.Errorf("got  %v\nwant %v", &got, tc.want)
			}
		})
	}
}

// TestSamplingSaveRestore: rates survive a restart, those too old and those
// announced again since excepted.
func TestSamplingSaveRestore(t *testing.T) {
	now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	rates := func(id, rate uint32) []decode.OptionsRecord {
		return []decode.OptionsRecord{{Scopes: []decode.Field{u32(ieSelectorID, id)}, Options: []decode.Field{u32(ieSamplingInterval, rate)}}}
	}
	old := NewSampling(nil)
	old.now = func() time.Time { return now.Add(-2 * time.Hour) }
	old.Learn(exporter, 0, rates(1, 10))
	old.now = func() time.Time { return now }
	old.Learn(exporter, 0, rates(2, 20))
	old.Learn(exporter, 0, rates(3, 30))

	s := NewSampling(nil)
	s.now = func() time.Time { return now.Add(time.Minute) }
	s.Learn(exporter, 0, rates(3, 31))
	if n := s.Restore(old.Save(), now.Add(-time.Hour)); n != 1 {
		t.Errorf("restored %d, want 1", n)
	}
	for id, want := range map[uint32]uint32{1: 0, 2: 20, 3: 31} {
		// Domain 9 finds a sampler only through the cross-domain index.
		if got := s.rate(exporter, 9, &decode.Record{Fields: []decode.Field{u32(ieSelectorID, id)}}); got != want {
			t.Errorf("sampler %d: rate %d, want %d", id, got, want)
		}
	}
}
