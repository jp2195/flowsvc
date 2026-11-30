package pcap

import (
	"encoding/binary"
	"net/netip"
	"slices"
	"time"
)

// Datagram is one UDP datagram from a capture.
type Datagram struct {
	Time     time.Time
	Src, Dst netip.AddrPort
	// Payload is valid until the next call to Decode or to the Reader's
	// Next.
	Payload []byte
}

// Stats counts what Decode saw and why it skipped what it skipped.
type Stats struct {
	Packets     uint64 // given to Decode
	Datagrams   uint64 // UDP datagrams returned
	NotUDP      uint64 // other protocols, ARP, and the like
	UnknownLink uint64 // a link type this package does not decode
	Truncated   uint64 // cut short by the capture's snap length
	Malformed   uint64 // headers that do not hold together
	Fragments   uint64 // IP fragments seen
	Reassembled uint64 // datagrams rebuilt from fragments
	// FragmentsLost counts fragmented datagrams given up on: evicted to
	// bound memory, or larger than any datagram. Incomplete ones still
	// pending at the end are Decoder.Pending.
	FragmentsLost uint64
}

// Limits on reassembly, so a capture full of stray fragments cannot grow
// without bound.
const (
	maxPendingDatagrams = 1024
	maxFragmentsPerDgm  = 64
	maxReassembled      = 1 << 16
)

// Decoder turns packets into UDP datagrams, reassembling IP fragments.
type Decoder struct {
	stats   Stats
	pending map[fragKey]*fragments
	order   []fragKey // oldest first, for eviction
	out     []byte    // the last reassembled payload
}

type fragKey struct {
	src, dst netip.Addr
	id       uint32
	proto    uint8
}

type fragments struct {
	pieces []piece
	total  int // -1 until the last fragment arrives
}

type piece struct {
	off  int
	data []byte
}

// NewDecoder returns a Decoder with nothing pending.
func NewDecoder() *Decoder {
	return &Decoder{pending: map[fragKey]*fragments{}}
}

// Stats returns the counts so far.
func (d *Decoder) Stats() Stats { return d.stats }

// Pending is how many fragmented datagrams still lack a fragment.
func (d *Decoder) Pending() int { return len(d.pending) }

// Decode returns p's UDP datagram, if it holds one (or completes one).
func (d *Decoder) Decode(p Packet) (Datagram, bool) {
	d.stats.Packets++
	if p.Truncated {
		d.stats.Truncated++
		return Datagram{}, false
	}
	b := p.Data
	switch p.LinkType {
	case LinkEthernet:
		if len(b) < 14 {
			d.stats.Malformed++
			return Datagram{}, false
		}
		et := binary.BigEndian.Uint16(b[12:])
		b = b[14:]
		for et == 0x8100 || et == 0x88a8 || et == 0x9100 { // VLAN tags
			if len(b) < 4 {
				d.stats.Malformed++
				return Datagram{}, false
			}
			et, b = binary.BigEndian.Uint16(b[2:]), b[4:]
		}
		return d.ether(p.Time, et, b)
	case LinkSLL:
		if len(b) < 16 {
			d.stats.Malformed++
			return Datagram{}, false
		}
		return d.ether(p.Time, binary.BigEndian.Uint16(b[14:]), b[16:])
	case LinkSLL2:
		if len(b) < 20 {
			d.stats.Malformed++
			return Datagram{}, false
		}
		return d.ether(p.Time, binary.BigEndian.Uint16(b), b[20:])
	case LinkNull, LinkLoop:
		// The 4-byte family is in the capturing host's byte order, and its
		// IPv6 value differs by OS; the IP version nibble says it all.
		if len(b) < 4 {
			d.stats.Malformed++
			return Datagram{}, false
		}
		return d.ip(p.Time, b[4:])
	case LinkRaw, LinkIPv4, LinkIPv6:
		return d.ip(p.Time, b)
	}
	d.stats.UnknownLink++
	return Datagram{}, false
}

func (d *Decoder) ether(t time.Time, et uint16, b []byte) (Datagram, bool) {
	switch et {
	case 0x0800:
		return d.ipv4(t, b)
	case 0x86dd:
		return d.ipv6(t, b)
	}
	d.stats.NotUDP++
	return Datagram{}, false
}

func (d *Decoder) ip(t time.Time, b []byte) (Datagram, bool) {
	if len(b) == 0 {
		d.stats.Malformed++
		return Datagram{}, false
	}
	switch b[0] >> 4 {
	case 4:
		return d.ipv4(t, b)
	case 6:
		return d.ipv6(t, b)
	}
	d.stats.NotUDP++
	return Datagram{}, false
}

func (d *Decoder) ipv4(t time.Time, b []byte) (Datagram, bool) {
	if len(b) < 20 || b[0]>>4 != 4 {
		d.stats.Malformed++
		return Datagram{}, false
	}
	hl, total := int(b[0]&0x0f)*4, int(binary.BigEndian.Uint16(b[2:]))
	if hl < 20 || total < hl {
		d.stats.Malformed++
		return Datagram{}, false
	}
	if total > len(b) {
		d.stats.Truncated++
		return Datagram{}, false
	}
	src, dst := netip.AddrFrom4([4]byte(b[12:16])), netip.AddrFrom4([4]byte(b[16:20]))
	proto, ff := b[9], binary.BigEndian.Uint16(b[6:])
	if proto != 17 {
		d.stats.NotUDP++
		return Datagram{}, false
	}
	payload := b[hl:total] // past total is Ethernet padding
	if ff&0x2000 != 0 || ff&0x1fff != 0 {
		key := fragKey{src: src, dst: dst, id: uint32(binary.BigEndian.Uint16(b[4:])), proto: proto}
		var ok bool
		if payload, ok = d.fragment(key, int(ff&0x1fff)*8, ff&0x2000 != 0, payload); !ok {
			return Datagram{}, false
		}
	}
	return d.udp(t, src, dst, payload)
}

func (d *Decoder) ipv6(t time.Time, b []byte) (Datagram, bool) {
	if len(b) < 40 || b[0]>>4 != 6 {
		d.stats.Malformed++
		return Datagram{}, false
	}
	plen := int(binary.BigEndian.Uint16(b[4:]))
	if 40+plen > len(b) {
		d.stats.Truncated++
		return Datagram{}, false
	}
	src, dst := netip.AddrFrom16([16]byte(b[8:24])), netip.AddrFrom16([16]byte(b[24:40]))
	next, rest := b[6], b[40:40+plen]
	for range 8 { // extension headers, a bounded chain
		switch next {
		case 0, 43, 60: // hop-by-hop, routing, destination options
			if len(rest) < 8 || len(rest) < (int(rest[1])+1)*8 {
				d.stats.Malformed++
				return Datagram{}, false
			}
			next, rest = rest[0], rest[(int(rest[1])+1)*8:]
		case 44: // fragment
			if len(rest) < 8 {
				d.stats.Malformed++
				return Datagram{}, false
			}
			if rest[0] != 17 {
				d.stats.NotUDP++
				return Datagram{}, false
			}
			v := binary.BigEndian.Uint16(rest[2:])
			key := fragKey{src: src, dst: dst, id: binary.BigEndian.Uint32(rest[4:]), proto: rest[0]}
			payload, ok := d.fragment(key, int(v>>3)*8, v&1 != 0, rest[8:])
			if !ok {
				return Datagram{}, false
			}
			return d.udp(t, src, dst, payload)
		case 17:
			return d.udp(t, src, dst, rest)
		default:
			d.stats.NotUDP++
			return Datagram{}, false
		}
	}
	d.stats.Malformed++
	return Datagram{}, false
}

func (d *Decoder) udp(t time.Time, src, dst netip.Addr, b []byte) (Datagram, bool) {
	if len(b) < 8 {
		d.stats.Malformed++
		return Datagram{}, false
	}
	n := int(binary.BigEndian.Uint16(b[4:]))
	switch {
	case n == 0 && len(b) > 0xffff: // an IPv6 jumbogram says 0
	case n < 8 || n > len(b):
		d.stats.Malformed++
		return Datagram{}, false
	default:
		b = b[:n]
	}
	d.stats.Datagrams++
	return Datagram{
		Time:    t,
		Src:     netip.AddrPortFrom(src, binary.BigEndian.Uint16(b)),
		Dst:     netip.AddrPortFrom(dst, binary.BigEndian.Uint16(b[2:])),
		Payload: b[8:],
	}, true
}

// fragment files one fragment and, once every byte of its datagram is
// in, returns the datagram's transport payload.
func (d *Decoder) fragment(k fragKey, off int, more bool, data []byte) ([]byte, bool) {
	d.stats.Fragments++
	f := d.pending[k]
	if f == nil {
		if len(d.pending) >= maxPendingDatagrams {
			d.drop(d.order[0])
		}
		f = &fragments{total: -1}
		d.pending[k] = f
		d.order = append(d.order, k)
	}
	if !more {
		f.total = off + len(data)
	}
	if off+len(data) > maxReassembled || len(f.pieces) >= maxFragmentsPerDgm {
		d.drop(k)
		return nil, false
	}
	f.pieces = append(f.pieces, piece{off: off, data: slices.Clone(data)})
	if f.total < 0 {
		return nil, false
	}
	// Complete when the pieces, in order, leave no gap before total.
	slices.SortStableFunc(f.pieces, func(a, b piece) int { return a.off - b.off })
	covered := 0
	for _, p := range f.pieces {
		if covered >= f.total {
			break
		}
		if p.off > covered {
			return nil, false
		}
		covered = max(covered, p.off+len(p.data))
	}
	if covered < f.total {
		return nil, false
	}
	out := d.out[:0]
	if cap(out) < f.total {
		out = make([]byte, f.total)
	}
	out = out[:f.total]
	for _, p := range f.pieces { // where pieces overlap, the higher offset wins
		if p.off < f.total {
			copy(out[p.off:], p.data[:min(len(p.data), f.total-p.off)])
		}
	}
	d.out = out
	d.forget(k)
	d.stats.Reassembled++
	return out, true
}

// drop gives up on a datagram's fragments.
func (d *Decoder) drop(k fragKey) {
	d.stats.FragmentsLost++
	d.forget(k)
}

func (d *Decoder) forget(k fragKey) {
	delete(d.pending, k)
	if i := slices.Index(d.order, k); i >= 0 {
		d.order = slices.Delete(d.order, i, i+1)
	}
}
