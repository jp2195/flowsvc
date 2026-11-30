package decode

import "encoding/binary"

// sFlow sampled-header protocols (sFlow v5, header_protocol), the ones this
// parser understands.
const (
	sflowHeaderEthernet = 1
	sflowHeaderIPv4     = 11
	sflowHeaderIPv6     = 12
)

const (
	etherTypeIPv4  = 0x0800
	etherTypeIPv6  = 0x86dd
	etherTypeVLAN  = 0x8100
	etherTypeQinQ  = 0x88a8
	etherTypeMPLSU = 0x8847
	etherTypeMPLSM = 0x8848
)

// maxVLANTags and maxMPLSLabels bound the loops over stacked headers, so a
// crafted header cannot make one sample expensive.
const (
	maxVLANTags   = 4
	maxMPLSLabels = 16
	maxIPv6Ext    = 8
)

// header is what parseHeader found in one sampled packet header. The has*
// fields say which parts were reached.
type header struct {
	hasMAC           bool
	srcMAC, dstMAC   [6]byte
	hasVLAN          bool
	vlan             uint16
	etherType        uint16
	ipVersion        uint8 // 0 when no IP header was parsed
	src, dst         []byte
	proto            uint8
	tos              uint8
	hasPorts         bool
	srcPort, dstPort uint16
	hasTCPFlags      bool
	tcpFlags         uint8
	hasICMP          bool
	icmpType         uint8
	icmpCode         uint8
	flags            Flag
}

// parseHeader parses an sFlow sampled packet header from the link layer (or
// the network layer, for protocols 11 and 12) down to the transport ports.
// It never reads past data, records FlagHeaderTruncated when data ends
// early, and allocates nothing: src and dst alias data.
func parseHeader(protocol uint32, data []byte, h *header) {
	*h = header{}
	switch protocol {
	case sflowHeaderEthernet:
		parseEthernet(data, h)
	case sflowHeaderIPv4:
		h.etherType = etherTypeIPv4
		parseIPv4(data, h)
	case sflowHeaderIPv6:
		h.etherType = etherTypeIPv6
		parseIPv6(data, h)
	default:
		h.flags |= FlagHeaderUnparsed
	}
}

func parseEthernet(b []byte, h *header) {
	if len(b) < 14 {
		h.flags |= FlagHeaderTruncated
		return
	}
	h.hasMAC = true
	copy(h.dstMAC[:], b[0:6])
	copy(h.srcMAC[:], b[6:12])
	et := binary.BigEndian.Uint16(b[12:14])
	b = b[14:]
	for i := 0; (et == etherTypeVLAN || et == etherTypeQinQ) && i < maxVLANTags; i++ {
		if len(b) < 4 {
			h.etherType = et
			h.flags |= FlagHeaderTruncated
			return
		}
		if !h.hasVLAN { // the outermost tag is the one the switch saw
			h.hasVLAN = true
			h.vlan = binary.BigEndian.Uint16(b[0:2]) & 0x0fff
		}
		et = binary.BigEndian.Uint16(b[2:4])
		b = b[4:]
	}
	h.etherType = et
	switch et {
	case etherTypeIPv4:
		parseIPv4(b, h)
	case etherTypeIPv6:
		parseIPv6(b, h)
	case etherTypeMPLSU, etherTypeMPLSM:
		parseMPLS(b, h)
	default:
		h.flags |= FlagHeaderUnparsed
	}
}

// parseMPLS skips the label stack and parses the IP packet under it,
// choosing IPv4 or IPv6 by its version nibble: MPLS does not say.
func parseMPLS(b []byte, h *header) {
	for i := 0; ; i++ {
		if i == maxMPLSLabels {
			h.flags |= FlagHeaderUnparsed
			return
		}
		if len(b) < 4 {
			h.flags |= FlagHeaderTruncated
			return
		}
		bottom := b[2]&0x01 != 0
		b = b[4:]
		if bottom {
			break
		}
	}
	if len(b) < 1 {
		h.flags |= FlagHeaderTruncated
		return
	}
	switch b[0] >> 4 {
	case 4:
		parseIPv4(b, h)
	case 6:
		parseIPv6(b, h)
	default:
		h.flags |= FlagHeaderUnparsed
	}
}

func parseIPv4(b []byte, h *header) {
	if len(b) < 20 {
		h.flags |= FlagHeaderTruncated
		return
	}
	ihl := int(b[0]&0x0f) * 4
	if b[0]>>4 != 4 || ihl < 20 {
		h.flags |= FlagHeaderUnparsed
		return
	}
	h.ipVersion = 4
	h.tos = b[1]
	h.proto = b[9]
	h.src = b[12:16]
	h.dst = b[16:20]
	// Only the first fragment carries the transport header.
	if binary.BigEndian.Uint16(b[6:8])&0x1fff != 0 {
		return
	}
	if len(b) < ihl {
		h.flags |= FlagHeaderTruncated
		return
	}
	parseTransport(b[ihl:], h)
}

func parseIPv6(b []byte, h *header) {
	if len(b) < 40 {
		h.flags |= FlagHeaderTruncated
		return
	}
	if b[0]>>4 != 6 {
		h.flags |= FlagHeaderUnparsed
		return
	}
	h.ipVersion = 6
	h.tos = b[0]<<4 | b[1]>>4 // traffic class
	h.src = b[8:24]
	h.dst = b[24:40]
	next := b[6]
	b = b[40:]
	for i := 0; i < maxIPv6Ext; i++ {
		switch next {
		case 0, 43, 60: // hop-by-hop, routing, destination options
			if len(b) < 8 {
				h.proto = next
				h.flags |= FlagHeaderTruncated
				return
			}
			n := (int(b[1]) + 1) * 8
			if len(b) < n {
				h.proto = next
				h.flags |= FlagHeaderTruncated
				return
			}
			next = b[0]
			b = b[n:]
		case 44: // fragment
			if len(b) < 8 {
				h.proto = next
				h.flags |= FlagHeaderTruncated
				return
			}
			h.proto = b[0]
			if binary.BigEndian.Uint16(b[2:4])&0xfff8 != 0 {
				return // not the first fragment: no transport header
			}
			next = b[0]
			b = b[8:]
		default:
			h.proto = next
			parseTransport(b, h)
			return
		}
	}
	h.proto = next
	h.flags |= FlagHeaderUnparsed
}

func parseTransport(b []byte, h *header) {
	switch h.proto {
	case 6: // TCP
		if len(b) < 14 {
			h.flags |= FlagHeaderTruncated
			return
		}
		h.hasPorts, h.hasTCPFlags = true, true
		h.srcPort = binary.BigEndian.Uint16(b[0:2])
		h.dstPort = binary.BigEndian.Uint16(b[2:4])
		h.tcpFlags = b[13]
	case 17, 132: // UDP, SCTP: ports in the same place
		if len(b) < 4 {
			h.flags |= FlagHeaderTruncated
			return
		}
		h.hasPorts = true
		h.srcPort = binary.BigEndian.Uint16(b[0:2])
		h.dstPort = binary.BigEndian.Uint16(b[2:4])
	case 1, 58: // ICMP, ICMPv6
		if len(b) < 2 {
			h.flags |= FlagHeaderTruncated
			return
		}
		h.hasICMP = true
		h.icmpType, h.icmpCode = b[0], b[1]
	}
}
