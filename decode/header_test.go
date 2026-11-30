package decode

import (
	"bytes"
	"testing"
)

func TestParseHeader(t *testing.T) {
	src4, dst4 := ip4("198.51.100.7"), ip4("203.0.113.9")
	src6, dst6 := ip6("2001:db8::1"), ip6("2001:db8::2")
	tcp := tcpHeader(51515, 443, 0x12)
	udp := udpHeader(5353, 53)
	icmp := []byte{3, 4, 0, 0} // destination unreachable, port unreachable

	// An IPv6 hop-by-hop options header (8 bytes) in front of UDP.
	hopByHop := append(wbuf{}.u8(17).u8(0).raw(make([]byte, 6)), udp...)
	// A first fragment (offset 0) and a later one (offset 8 bytes).
	frag6First := append(wbuf{}.u8(6).u8(0).u16(0).u32(1), tcp...)
	frag6Later := append(wbuf{}.u8(6).u8(0).u16(8<<3).u32(1), tcp...)
	mpls := func(inner []byte) []byte {
		// Two labels; the second has the bottom-of-stack bit.
		return append(wbuf{}.u32(100<<12).u32(200<<12|1<<8), inner...)
	}

	type want struct {
		ipVersion        uint8
		src, dst         []byte
		proto            uint8
		tos              uint8
		ports            bool
		srcPort, dstPort uint16
		tcpFlags         uint8
		icmp             bool
		icmpType         uint8
		vlan             uint16
		etherType        uint16
		flags            Flag
	}
	for _, tc := range []struct {
		name     string
		protocol uint32
		data     []byte
		want     want
	}{
		{"ethernet IPv4 TCP", sflowHeaderEthernet,
			ethernet(etherTypeIPv4, nil, ipv4Header(6, 0x28, src4, dst4, 0, tcp)),
			want{ipVersion: 4, src: src4, dst: dst4, proto: 6, tos: 0x28, ports: true,
				srcPort: 51515, dstPort: 443, tcpFlags: 0x12, etherType: etherTypeIPv4}},
		{"two VLAN tags keep the outer one", sflowHeaderEthernet,
			ethernet(etherTypeIPv4, []uint16{100, 200}, ipv4Header(17, 0, src4, dst4, 0, udp)),
			want{ipVersion: 4, src: src4, dst: dst4, proto: 17, ports: true,
				srcPort: 5353, dstPort: 53, vlan: 100, etherType: etherTypeIPv4}},
		{"IPv4 later fragment has no ports", sflowHeaderEthernet,
			ethernet(etherTypeIPv4, nil, ipv4Header(6, 0, src4, dst4, 185, tcp)),
			want{ipVersion: 4, src: src4, dst: dst4, proto: 6, etherType: etherTypeIPv4}},
		{"IPv4 ICMP", sflowHeaderIPv4,
			ipv4Header(1, 0, src4, dst4, 0, icmp),
			want{ipVersion: 4, src: src4, dst: dst4, proto: 1, icmp: true, icmpType: 3, etherType: etherTypeIPv4}},
		{"IPv6 hop-by-hop then UDP", sflowHeaderIPv6,
			ipv6Header(0, 0xb8, src6, dst6, hopByHop),
			want{ipVersion: 6, src: src6, dst: dst6, proto: 17, tos: 0xb8, ports: true,
				srcPort: 5353, dstPort: 53, etherType: etherTypeIPv6}},
		{"IPv6 first fragment has ports", sflowHeaderIPv6,
			ipv6Header(44, 0, src6, dst6, frag6First),
			want{ipVersion: 6, src: src6, dst: dst6, proto: 6, ports: true,
				srcPort: 51515, dstPort: 443, tcpFlags: 0x12, etherType: etherTypeIPv6}},
		{"IPv6 later fragment has no ports", sflowHeaderIPv6,
			ipv6Header(44, 0, src6, dst6, frag6Later),
			want{ipVersion: 6, src: src6, dst: dst6, proto: 6, etherType: etherTypeIPv6}},
		{"MPLS over IPv4", sflowHeaderEthernet,
			ethernet(etherTypeMPLSU, nil, mpls(ipv4Header(17, 0, src4, dst4, 0, udp))),
			want{ipVersion: 4, src: src4, dst: dst4, proto: 17, ports: true,
				srcPort: 5353, dstPort: 53, etherType: etherTypeMPLSU}},
		{"MPLS over IPv6", sflowHeaderEthernet,
			ethernet(etherTypeMPLSU, nil, mpls(ipv6Header(17, 0, src6, dst6, udp))),
			want{ipVersion: 6, src: src6, dst: dst6, proto: 17, ports: true,
				srcPort: 5353, dstPort: 53, etherType: etherTypeMPLSU}},
		{"ARP is unparsed", sflowHeaderEthernet,
			ethernet(0x0806, nil, make([]byte, 28)),
			want{etherType: 0x0806, flags: FlagHeaderUnparsed}},
		{"unknown header protocol", 7, []byte{1, 2, 3},
			want{flags: FlagHeaderUnparsed}},
		{"IPv4 version nibble wrong", sflowHeaderIPv4,
			append([]byte{0x65}, make([]byte, 19)...),
			want{etherType: etherTypeIPv4, flags: FlagHeaderUnparsed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var h header
			parseHeader(tc.protocol, tc.data, &h)
			got := want{
				ipVersion: h.ipVersion, src: h.src, dst: h.dst, proto: h.proto, tos: h.tos,
				ports: h.hasPorts, srcPort: h.srcPort, dstPort: h.dstPort, tcpFlags: h.tcpFlags,
				icmp: h.hasICMP, icmpType: h.icmpType, vlan: h.vlan, etherType: h.etherType, flags: h.flags,
			}
			if !bytes.Equal(got.src, tc.want.src) || !bytes.Equal(got.dst, tc.want.dst) {
				t.Errorf("addresses = %x -> %x, want %x -> %x", got.src, got.dst, tc.want.src, tc.want.dst)
			}
			got.src, got.dst = tc.want.src, tc.want.dst
			if got.ipVersion != tc.want.ipVersion || got.proto != tc.want.proto || got.tos != tc.want.tos ||
				got.ports != tc.want.ports || got.srcPort != tc.want.srcPort || got.dstPort != tc.want.dstPort ||
				got.tcpFlags != tc.want.tcpFlags || got.icmp != tc.want.icmp || got.icmpType != tc.want.icmpType ||
				got.vlan != tc.want.vlan || got.etherType != tc.want.etherType || got.flags != tc.want.flags {
				t.Errorf("got  %+v\nwant %+v", got, tc.want)
			}
		})
	}
}

// TestParseHeaderEveryTruncation cuts a full Ethernet/VLAN/IPv4/TCP header
// at every length. The parser needs the first 14 bytes of TCP (ports, then
// flags at offset 13): any shorter cut must be flagged truncated and report
// no ports, and any cut at or past that point must parse cleanly.
func TestParseHeaderEveryTruncation(t *testing.T) {
	full := ethernet(etherTypeIPv4, []uint16{100},
		ipv4Header(6, 0, ip4("198.51.100.7"), ip4("203.0.113.9"), 0, tcpHeader(1, 2, 0x02)))
	need := 14 + 4 + 20 + 14 // Ethernet, one VLAN tag, IPv4, TCP through the flags
	var h header
	for n := range len(full) + 1 {
		parseHeader(sflowHeaderEthernet, full[:n], &h)
		if n < need {
			if h.hasPorts || h.flags&FlagHeaderTruncated == 0 {
				t.Errorf("cut at %d: ports = %v, flags = %b; want no ports, truncated", n, h.hasPorts, h.flags)
			}
		} else if !h.hasPorts || h.flags != 0 || h.tcpFlags != 0x02 {
			t.Errorf("cut at %d: ports = %v, tcp flags = %#x, flags = %b; want ports, 0x02, none",
				n, h.hasPorts, h.tcpFlags, h.flags)
		}
	}
}
