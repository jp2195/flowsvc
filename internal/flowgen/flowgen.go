// Package flowgen encodes flows as the datagrams an exporter would send:
// IPFIX (RFC 7011), NetFlow v9 (RFC 3954) and NetFlow v5, with their
// templates and a sampling-rate options record.
//
// It is the synthetic traffic behind flowctl gen and the collector's tests.
// Each Exporter keeps the state a real exporter keeps -- sequence numbers,
// its boot time -- so a stream of its datagrams decodes the way a real
// device's would.
package flowgen

import (
	"encoding/binary"
	"net/netip"
	"time"
)

// Flow is one flow to encode.
type Flow struct {
	Src, Dst         netip.Addr // both IPv4 or both IPv6
	SrcPort, DstPort uint16
	Proto            uint8
	TCPFlags         uint8
	ToS              uint8
	Bytes, Packets   uint64 // as the exporter counted them: before sampling
	Start, End       time.Time
	InIf, OutIf      uint32
	SrcAS, DstAS     uint32
	NextHop          netip.Addr // the same family as Src, or invalid
}

// Protocol is an export protocol flowgen encodes.
type Protocol int

const (
	IPFIX Protocol = iota
	NetFlowV9
	NetFlowV5
)

// Template IDs. IPv4 and IPv6 flows need different templates.
const (
	TemplateIPv4    uint16 = 256
	TemplateIPv6    uint16 = 257
	TemplateOptions uint16 = 258
)

// Exporter encodes datagrams for one simulated exporter and observation
// domain. It is not safe for concurrent use.
type Exporter struct {
	Protocol Protocol
	// Domain is the IPFIX observation domain or NetFlow v9 source ID.
	Domain uint32
	// SamplingInterval is announced in the options record (IPFIX, v9) or
	// the header (v5). 0 announces none.
	SamplingInterval uint32
	// Boot is when the simulated exporter started; NetFlow v5 and v9 give
	// flow times relative to it. Default: an hour before the first datagram.
	Boot time.Time

	seq uint32 // datagrams (v9), records (IPFIX, v5)
}

// Templates returns a datagram carrying every template and, when
// SamplingInterval is set, the sampling options record. NetFlow v5 has no
// templates: it returns nil.
func (e *Exporter) Templates(now time.Time) []byte {
	switch e.Protocol {
	case IPFIX:
		sets := [][]byte{set(2, append(ipfixTemplate(TemplateIPv4, v4Fields), ipfixTemplate(TemplateIPv6, v6Fields)...))}
		var recs int
		if e.SamplingInterval > 0 {
			sets = append(sets,
				set(3, ipfixOptionsTemplate()),
				set(TemplateOptions, be(nil).u32(e.Domain).u32(e.SamplingInterval)))
			recs++
		}
		return e.ipfixMessage(now, recs, sets...)
	case NetFlowV9:
		sets := [][]byte{set(0, append(v9Template(TemplateIPv4, v4Fields9), v9Template(TemplateIPv6, v6Fields9)...))}
		count := 2
		if e.SamplingInterval > 0 {
			sets = append(sets,
				set(1, v9OptionsTemplate()),
				set(TemplateOptions, be(nil).u32(0).u32(e.SamplingInterval)))
			count += 2
		}
		return e.v9Message(now, count, sets...)
	}
	return nil
}

// Data returns datagrams carrying flows, at most perDatagram flows each.
// IPv4 and IPv6 flows go in separate sets. NetFlow v5 cannot carry IPv6:
// those flows are left out.
func (e *Exporter) Data(now time.Time, flows []Flow, perDatagram int) [][]byte {
	if perDatagram <= 0 {
		perDatagram = 20
	}
	if e.Protocol == NetFlowV5 {
		perDatagram = min(perDatagram, 30) // v5 allows 30 records a datagram
	}
	var out [][]byte
	for len(flows) > 0 {
		n := min(perDatagram, len(flows))
		out = append(out, e.data(now, flows[:n]))
		flows = flows[n:]
	}
	return out
}

func (e *Exporter) data(now time.Time, flows []Flow) []byte {
	if e.Boot.IsZero() {
		e.Boot = now.Add(-time.Hour)
	}
	var v4, v6 []Flow
	for _, f := range flows {
		if f.Src.Is4() {
			v4 = append(v4, f)
		} else {
			v6 = append(v6, f)
		}
	}
	switch e.Protocol {
	case IPFIX:
		var sets [][]byte
		if len(v4) > 0 {
			sets = append(sets, set(TemplateIPv4, e.ipfixRecords(v4)))
		}
		if len(v6) > 0 {
			sets = append(sets, set(TemplateIPv6, e.ipfixRecords(v6)))
		}
		return e.ipfixMessage(now, len(flows), sets...)
	case NetFlowV9:
		var sets [][]byte
		if len(v4) > 0 {
			sets = append(sets, set(TemplateIPv4, e.v9Records(v4)))
		}
		if len(v6) > 0 {
			sets = append(sets, set(TemplateIPv6, e.v9Records(v6)))
		}
		return e.v9Message(now, len(flows), sets...)
	}
	return e.v5Message(now, v4)
}

// Field lists. IPFIX carries absolute millisecond times; NetFlow v9 the
// exporter-uptime times most v9 devices send.
type field struct{ id, length uint16 }

var (
	common = []field{{7, 2}, {11, 2}, {4, 1}, {6, 1}, {5, 1}, {1, 8}, {2, 8}, {10, 4}, {14, 4}, {16, 4}, {17, 4}}

	v4Fields  = append([]field{{8, 4}, {12, 4}, {15, 4}}, append(common, field{152, 8}, field{153, 8})...)
	v6Fields  = append([]field{{27, 16}, {28, 16}, {62, 16}}, append(common, field{152, 8}, field{153, 8})...)
	v4Fields9 = append([]field{{8, 4}, {12, 4}, {15, 4}}, append(common, field{22, 4}, field{21, 4})...)
	v6Fields9 = append([]field{{27, 16}, {28, 16}, {62, 16}}, append(common, field{22, 4}, field{21, 4})...)
)

func (e *Exporter) ipfixRecords(flows []Flow) []byte {
	var b buf
	for _, f := range flows {
		b = b.addrs(f).common(f).u64(uint64(f.Start.UnixMilli())).u64(uint64(f.End.UnixMilli()))
	}
	return b
}

func (e *Exporter) v9Records(flows []Flow) []byte {
	var b buf
	for _, f := range flows {
		b = b.addrs(f).common(f).u32(e.uptime(f.Start)).u32(e.uptime(f.End))
	}
	return b
}

// uptime is t in milliseconds since Boot, in the 32-bit counter NetFlow
// uses, which wraps every 49.7 days.
func (e *Exporter) uptime(t time.Time) uint32 { return uint32(t.Sub(e.Boot).Milliseconds()) }

func (b buf) addrs(f Flow) buf {
	nh := f.NextHop
	if !nh.IsValid() {
		if f.Src.Is4() {
			nh = netip.IPv4Unspecified()
		} else {
			nh = netip.IPv6Unspecified()
		}
	}
	return b.raw(f.Src.AsSlice()).raw(f.Dst.AsSlice()).raw(nh.AsSlice())
}

func (b buf) common(f Flow) buf {
	return b.u16(f.SrcPort).u16(f.DstPort).u8(f.Proto).u8(f.TCPFlags).u8(f.ToS).
		u64(f.Bytes).u64(f.Packets).u32(f.InIf).u32(f.OutIf).u32(f.SrcAS).u32(f.DstAS)
}

// IPFIX.

func ipfixTemplate(id uint16, fs []field) []byte {
	b := be(nil).u16(id).u16(uint16(len(fs)))
	for _, f := range fs {
		b = b.u16(f.id).u16(f.length)
	}
	return b
}

// ipfixOptionsTemplate scopes samplingInterval (34) to the observation
// domain (149): a rate for the whole exporter.
func ipfixOptionsTemplate() []byte {
	return be(nil).u16(TemplateOptions).u16(2).u16(1).u16(149).u16(4).u16(34).u16(4)
}

func (e *Exporter) ipfixMessage(now time.Time, records int, sets ...[]byte) []byte {
	n := 16
	for _, s := range sets {
		n += len(s)
	}
	b := be(make([]byte, 0, n)).u16(10).u16(uint16(n)).u32(uint32(now.Unix())).u32(e.seq).u32(e.Domain)
	e.seq += uint32(records) // IPFIX counts data records sent
	for _, s := range sets {
		b = b.raw(s)
	}
	return b
}

// NetFlow v9.

func v9Template(id uint16, fs []field) []byte { return ipfixTemplate(id, fs) }

// v9OptionsTemplate scopes samplingInterval (34) to the system (scope 1).
func v9OptionsTemplate() []byte {
	return be(nil).u16(TemplateOptions).u16(4).u16(4).u16(1).u16(4).u16(34).u16(4)
}

func (e *Exporter) v9Message(now time.Time, count int, sets ...[]byte) []byte {
	if e.Boot.IsZero() {
		e.Boot = now.Add(-time.Hour)
	}
	b := be(nil).u16(9).u16(uint16(count)).u32(e.uptime(now)).u32(uint32(now.Unix())).u32(e.seq).u32(e.Domain)
	e.seq++ // v9 counts datagrams
	for _, s := range sets {
		b = b.raw(s)
	}
	return b
}

// NetFlow v5.

func (e *Exporter) v5Message(now time.Time, flows []Flow) []byte {
	b := be(nil).u16(5).u16(uint16(len(flows))).u32(e.uptime(now)).
		u32(uint32(now.Unix())).u32(uint32(now.Nanosecond())).u32(e.seq).
		u8(0).u8(0).u16(uint16(min(e.SamplingInterval, 0x3fff)))
	e.seq += uint32(len(flows))
	for _, f := range flows {
		nh := f.NextHop
		if !nh.IsValid() {
			nh = netip.IPv4Unspecified()
		}
		b = b.raw(f.Src.AsSlice()).raw(f.Dst.AsSlice()).raw(nh.AsSlice()).
			u16(uint16(f.InIf)).u16(uint16(f.OutIf)).u32(uint32(f.Packets)).u32(uint32(f.Bytes)).
			u32(e.uptime(f.Start)).u32(e.uptime(f.End)).u16(f.SrcPort).u16(f.DstPort).
			u8(0).u8(f.TCPFlags).u8(f.Proto).u8(f.ToS).u16(uint16(f.SrcAS)).u16(uint16(f.DstAS)).
			u8(0).u8(0).u16(0)
	}
	return b
}

// set wraps a set body with its ID and length.
func set(id uint16, body []byte) []byte {
	return be(make([]byte, 0, 4+len(body))).u16(id).u16(uint16(4 + len(body))).raw(body)
}

type buf []byte

func be(b []byte) buf          { return buf(b) }
func (b buf) u8(v uint8) buf   { return append(b, v) }
func (b buf) u16(v uint16) buf { return binary.BigEndian.AppendUint16(b, v) }
func (b buf) u32(v uint32) buf { return binary.BigEndian.AppendUint32(b, v) }
func (b buf) u64(v uint64) buf { return binary.BigEndian.AppendUint64(b, v) }
func (b buf) raw(v []byte) buf { return append(b, v...) }
