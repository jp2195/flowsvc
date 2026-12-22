package decode

// Builders for the datagrams the tests decode. Each writes the wire format
// from its RFC or the sFlow v5 spec directly, so a test states the bytes an
// exporter would send rather than what any decoder expects.
//
// Addresses and AS numbers come from the documentation ranges (RFC 5737,
// RFC 3849, RFC 5398).

import (
	"encoding/binary"
	"net/netip"
)

type wbuf []byte

func (b wbuf) u8(v uint8) wbuf   { return append(b, v) }
func (b wbuf) u16(v uint16) wbuf { return binary.BigEndian.AppendUint16(b, v) }
func (b wbuf) u32(v uint32) wbuf { return binary.BigEndian.AppendUint32(b, v) }
func (b wbuf) raw(v []byte) wbuf { return append(b, v...) }

func ip4(s string) []byte {
	a := netip.MustParseAddr(s).As4()
	return a[:]
}

func ip6(s string) []byte {
	a := netip.MustParseAddr(s).As16()
	return a[:]
}

// NetFlow v5 (Cisco's fixed format: a 24-byte header, 48-byte records).

type v5Record struct {
	src, dst, nextHop []byte
	in, out           uint16
	pkts, octets      uint32
	first, last       uint32
	srcPort, dstPort  uint16
	tcpFlags, proto   uint8
	tos               uint8
	srcAS, dstAS      uint16
	srcMask, dstMask  uint8
}

func netflowV5(samplingInterval uint16, recs ...v5Record) []byte {
	b := wbuf{}.u16(5).u16(uint16(len(recs))).
		u32(123_456).       // sys uptime, ms
		u32(1_764_513_600). // unix secs
		u32(42).            // unix nsecs
		u32(1000).          // flow sequence
		u8(0).u8(0).        // engine type, id
		u16(samplingInterval)
	for _, r := range recs {
		b = b.raw(r.src).raw(r.dst).raw(r.nextHop).
			u16(r.in).u16(r.out).u32(r.pkts).u32(r.octets).u32(r.first).u32(r.last).
			u16(r.srcPort).u16(r.dstPort).u8(0).u8(r.tcpFlags).u8(r.proto).u8(r.tos).
			u16(r.srcAS).u16(r.dstAS).u8(r.srcMask).u8(r.dstMask).u16(0)
	}
	return b
}

// NetFlow v9 (RFC 3954) and IPFIX (RFC 7011).

type tfield struct {
	id         uint16
	length     uint16
	enterprise uint32 // IPFIX only; sets the enterprise bit
}

// set wraps a set body with its ID and length.
func set(id uint16, body []byte) []byte {
	return wbuf{}.u16(id).u16(uint16(4 + len(body))).raw(body)
}

func templateRecord(id uint16, fields ...tfield) []byte {
	b := wbuf{}.u16(id).u16(uint16(len(fields)))
	for _, f := range fields {
		if f.enterprise != 0 {
			b = b.u16(f.id | 0x8000).u16(f.length).u32(f.enterprise)
		} else {
			b = b.u16(f.id).u16(f.length)
		}
	}
	return b
}

func ipfixOptionsTemplate(id uint16, scopes []tfield, options []tfield) []byte {
	b := wbuf{}.u16(id).u16(uint16(len(scopes) + len(options))).u16(uint16(len(scopes)))
	for _, f := range append(append([]tfield{}, scopes...), options...) {
		if f.enterprise != 0 {
			b = b.u16(f.id | 0x8000).u16(f.length).u32(f.enterprise)
		} else {
			b = b.u16(f.id).u16(f.length)
		}
	}
	return b
}

func netflowV9(sourceID uint32, sets ...[]byte) []byte {
	b := wbuf{}.u16(9).u16(uint16(len(sets))).
		u32(123_456).       // sys uptime, ms
		u32(1_764_513_600). // unix secs
		u32(7).             // package sequence
		u32(sourceID)
	for _, s := range sets {
		b = b.raw(s)
	}
	return b
}

func ipfix(domain uint32, sets ...[]byte) []byte {
	n := 16
	for _, s := range sets {
		n += len(s)
	}
	b := wbuf{}.u16(10).u16(uint16(n)).
		u32(1_764_513_600). // export time
		u32(99).            // sequence
		u32(domain)
	for _, s := range sets {
		b = b.raw(s)
	}
	return b
}

// sFlow v5 (sflow.org, sFlow Version 5). XDR: big-endian, opaque data
// padded to 4 bytes.

func xdrOpaque(b wbuf, data []byte) wbuf {
	b = b.raw(data)
	for i := len(data); i%4 != 0; i++ {
		b = b.u8(0)
	}
	return b
}

func sflowRecord(format uint32, body []byte) []byte {
	return wbuf{}.u32(format).u32(uint32(len(body))).raw(body)
}

func sflowRawHeader(protocol, frameLength uint32, hdr []byte) []byte {
	b := wbuf{}.u32(protocol).u32(frameLength).u32(4).u32(uint32(len(hdr)))
	return sflowRecord(1, xdrOpaque(b, hdr))
}

func sflowExtSwitch(srcVlan, dstVlan uint32) []byte {
	return sflowRecord(1001, wbuf{}.u32(srcVlan).u32(0).u32(dstVlan).u32(0))
}

func sflowExtGateway(nextHop []byte, as, srcAS, srcPeerAS uint32, path ...uint32) []byte {
	b := wbuf{}.u32(1).raw(nextHop).u32(as).u32(srcAS).u32(srcPeerAS)
	if len(path) == 0 {
		b = b.u32(0)
	} else {
		b = b.u32(1).u32(2).u32(uint32(len(path))) // one AS_SEQUENCE segment
		for _, a := range path {
			b = b.u32(a)
		}
	}
	return sflowRecord(1003, b.u32(0).u32(100)) // no communities, local pref
}

func sflowFlowSample(rate, input, output uint32, records ...[]byte) []byte {
	return sflowFlowSampleFrom(3, rate, input, output, records...)
}

// sflowFlowSampleFrom is a sample taken by the interface with ifIndex source.
func sflowFlowSampleFrom(source, rate, input, output uint32, records ...[]byte) []byte {
	b := wbuf{}.u32(1). // sample sequence
				u32(source).
				u32(rate).u32(rate * 10).u32(0). // rate, pool, drops
				u32(input).u32(output).u32(uint32(len(records)))
	for _, r := range records {
		b = b.raw(r)
	}
	return wbuf{}.u32(1).u32(uint32(len(b))).raw(b)
}

func sflowExpandedFlowSample(rate, inFmt, in, outFmt, out uint32, records ...[]byte) []byte {
	b := wbuf{}.u32(1).u32(0).u32(3).
		u32(rate).u32(rate * 10).u32(0).
		u32(inFmt).u32(in).u32(outFmt).u32(out).u32(uint32(len(records)))
	for _, r := range records {
		b = b.raw(r)
	}
	return wbuf{}.u32(3).u32(uint32(len(b))).raw(b)
}

func sflowCounterSample() []byte {
	b := wbuf{}.u32(1).u32(3).u32(0) // sequence, source, no records
	return wbuf{}.u32(2).u32(uint32(len(b))).raw(b)
}

func sflowDatagram(agent []byte, subAgent uint32, samples ...[]byte) []byte {
	b := wbuf{}.u32(5).u32(1).raw(agent).u32(subAgent).u32(77).u32(654_321).u32(uint32(len(samples)))
	for _, s := range samples {
		b = b.raw(s)
	}
	return b
}

// Sampled packet headers, for sFlow raw header records.

func ethernet(etherType uint16, vlans []uint16, payload []byte) []byte {
	b := wbuf{}.raw([]byte{0x02, 0, 0, 0, 0, 0x02}).raw([]byte{0x02, 0, 0, 0, 0, 0x01})
	for _, v := range vlans {
		b = b.u16(etherTypeVLAN).u16(v)
	}
	return b.u16(etherType).raw(payload)
}

func ipv4Header(proto uint8, tos uint8, src, dst []byte, fragOffset uint16, l4 []byte) []byte {
	return wbuf{}.u8(0x45).u8(tos).u16(uint16(20 + len(l4))).u16(0).u16(fragOffset).
		u8(64).u8(proto).u16(0).raw(src).raw(dst).raw(l4)
}

func ipv6Header(next uint8, tclass uint8, src, dst []byte, rest []byte) []byte {
	return wbuf{}.u8(0x60 | tclass>>4).u8(tclass << 4).u16(0).u16(uint16(len(rest))).u8(next).u8(64).
		raw(src).raw(dst).raw(rest)
}

func tcpHeader(src, dst uint16, flags uint8) []byte {
	return wbuf{}.u16(src).u16(dst).u32(1).u32(0).u8(0x50).u8(flags).u16(0).u16(0).u16(0)
}

func udpHeader(src, dst uint16) []byte {
	return wbuf{}.u16(src).u16(dst).u16(8).u16(0)
}
