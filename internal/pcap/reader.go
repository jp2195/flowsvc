// Package pcap reads the UDP datagrams out of a packet capture: libpcap
// files (tcpdump -w) and pcapng (Wireshark, newer tcpdump), on the link
// types flow export is captured on, IPv4 and IPv6, with fragments
// reassembled. It feeds flowctl replay and the capture-based tests; nothing
// on the collector's path uses it.
package pcap

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"time"
)

// Link types this package decodes (LINKTYPE_* in the tcpdump.org list).
const (
	LinkNull     = 0   // BSD loopback: a 4-byte address family
	LinkEthernet = 1   // Ethernet, with any 802.1Q / 802.1ad tags
	LinkRaw      = 101 // raw IPv4 or IPv6
	LinkLoop     = 108 // OpenBSD loopback: like LinkNull
	LinkSLL      = 113 // Linux "any" device, v1
	LinkIPv4     = 228
	LinkIPv6     = 229
	LinkSLL2     = 276 // Linux "any" device, v2
)

// maxRecord bounds one packet record. Flow export is at most a 64 KiB
// datagram, so a larger record means a corrupt file, and it is refused
// before anything that size is allocated.
const maxRecord = 256 << 10

// Packet is one captured frame.
type Packet struct {
	Time     time.Time
	LinkType uint32
	// Data is the captured bytes. It is reused by the next call to Next.
	Data []byte
	// Truncated: the capture kept fewer bytes than were on the wire (the
	// snap length was too small).
	Truncated bool
}

// Reader reads packets from a libpcap or pcapng file.
type Reader struct {
	r   *bufio.Reader
	off int64 // of the next byte to read
	bo  binary.ByteOrder
	buf []byte

	ng bool
	// libpcap
	nano bool
	link uint32
	// pcapng: the current section's interfaces, by index
	ifaces []iface
}

type iface struct {
	link uint32
	// a timestamp unit is 10^-exp seconds, or 2^-exp when pow2
	exp  uint8
	pow2 bool
}

const (
	magicMicro = 0xa1b2c3d4
	magicNano  = 0xa1b23c4d
	ngSHB      = 0x0a0d0d0a
	ngBOM      = 0x1a2b3c4d
)

// NewReader reads the file header and tells libpcap from pcapng.
func NewReader(r io.Reader) (*Reader, error) {
	pr := &Reader{r: bufio.NewReaderSize(r, 64<<10)}
	head, err := pr.r.Peek(4)
	if err != nil {
		return nil, fmt.Errorf("pcap: reading the file header: %w", unexpected(err))
	}
	if binary.BigEndian.Uint32(head) == ngSHB {
		pr.ng = true
		return pr, nil // the section header is read as the first block
	}
	h := make([]byte, 24)
	if err := pr.read(h); err != nil {
		return nil, fmt.Errorf("pcap: reading the file header: %w", err)
	}
	switch {
	case binary.LittleEndian.Uint32(h) == magicMicro:
		pr.bo = binary.LittleEndian
	case binary.BigEndian.Uint32(h) == magicMicro:
		pr.bo = binary.BigEndian
	case binary.LittleEndian.Uint32(h) == magicNano:
		pr.bo, pr.nano = binary.LittleEndian, true
	case binary.BigEndian.Uint32(h) == magicNano:
		pr.bo, pr.nano = binary.BigEndian, true
	default:
		return nil, errors.New("pcap: not a libpcap or pcapng file")
	}
	// The low 16 bits are the link type; the upper ones say whether frames
	// carry an FCS, which flow export never needs.
	pr.link = pr.bo.Uint32(h[20:]) & 0xffff
	return pr, nil
}

// Next returns the next packet, or io.EOF after the last.
func (pr *Reader) Next() (Packet, error) {
	if pr.ng {
		return pr.nextNG()
	}
	h := make([]byte, 16)
	at := pr.off
	if err := pr.read(h); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) && pr.off == at {
			return Packet{}, io.EOF
		}
		return Packet{}, fmt.Errorf("pcap: record at offset %d: %w", at, err)
	}
	sec, frac := pr.bo.Uint32(h), pr.bo.Uint32(h[4:])
	capLen, origLen := pr.bo.Uint32(h[8:]), pr.bo.Uint32(h[12:])
	if capLen > maxRecord {
		return Packet{}, fmt.Errorf("pcap: record at offset %d: %d bytes, more than any flow datagram", at, capLen)
	}
	data, err := pr.bytes(int(capLen))
	if err != nil {
		return Packet{}, fmt.Errorf("pcap: record at offset %d: %w", at, err)
	}
	ns := int64(frac)
	if !pr.nano {
		ns *= 1000
	}
	return Packet{Time: time.Unix(int64(sec), ns).UTC(), LinkType: pr.link, Data: data, Truncated: capLen < origLen}, nil
}

func (pr *Reader) nextNG() (Packet, error) {
	for {
		at := pr.off
		h := make([]byte, 8)
		if err := pr.read(h); err != nil {
			if errors.Is(err, io.ErrUnexpectedEOF) && pr.off == at {
				return Packet{}, io.EOF
			}
			return Packet{}, fmt.Errorf("pcapng: block at offset %d: %w", at, err)
		}
		typ := binary.BigEndian.Uint32(h)
		if typ == ngSHB {
			// The section header sets the byte order of everything after
			// it, its own length included.
			bom := make([]byte, 4)
			if err := pr.read(bom); err != nil {
				return Packet{}, fmt.Errorf("pcapng: section header at offset %d: %w", at, err)
			}
			switch {
			case binary.BigEndian.Uint32(bom) == ngBOM:
				pr.bo = binary.BigEndian
			case binary.LittleEndian.Uint32(bom) == ngBOM:
				pr.bo = binary.LittleEndian
			default:
				return Packet{}, fmt.Errorf("pcapng: section header at offset %d: bad byte-order magic", at)
			}
			n, err := pr.blockLen(h[4:], at, 28)
			if err != nil {
				return Packet{}, err
			}
			if _, err := pr.bytes(n - 12); err != nil { // version, section length, options, trailer
				return Packet{}, fmt.Errorf("pcapng: section header at offset %d: %w", at, err)
			}
			pr.ifaces = pr.ifaces[:0]
			continue
		}
		if pr.bo == nil {
			return Packet{}, fmt.Errorf("pcapng: block at offset %d comes before any section header", at)
		}
		typ = pr.bo.Uint32(h)
		n, err := pr.blockLen(h[4:], at, 12)
		if err != nil {
			return Packet{}, err
		}
		body, err := pr.bytes(n - 8)
		if err != nil {
			return Packet{}, fmt.Errorf("pcapng: block at offset %d: %w", at, err)
		}
		body = body[:len(body)-4] // the trailing copy of the length
		p, ok, err := pr.block(typ, body)
		if err != nil {
			return Packet{}, fmt.Errorf("pcapng: block at offset %d: %w", at, err)
		}
		if ok {
			return p, nil
		}
	}
}

// blockLen checks a block's total length: a multiple of 4, at least min,
// at most maxRecord plus room for headers and options.
func (pr *Reader) blockLen(b []byte, at int64, minLen int) (int, error) {
	n := pr.bo.Uint32(b)
	if n%4 != 0 || int(n) < minLen || n > maxRecord+64<<10 {
		return 0, fmt.Errorf("pcapng: block at offset %d: bad length %d", at, n)
	}
	return int(n), nil
}

// block handles one block body; ok is true when it holds a packet.
func (pr *Reader) block(typ uint32, b []byte) (Packet, bool, error) {
	switch typ {
	case 1: // interface description
		if len(b) < 8 {
			return Packet{}, false, errors.New("short interface description")
		}
		ifc := iface{link: uint32(pr.bo.Uint16(b)), exp: 6}
		for code, val := range pr.options(b[8:]) {
			if code == 9 && len(val) == 1 { // if_tsresol
				ifc.pow2, ifc.exp = val[0]&0x80 != 0, val[0]&0x7f
				if (ifc.pow2 && ifc.exp > 30) || (!ifc.pow2 && ifc.exp > 18) {
					return Packet{}, false, fmt.Errorf("timestamp resolution %#x not supported", val[0])
				}
			}
		}
		pr.ifaces = append(pr.ifaces, ifc)
		return Packet{}, false, nil
	case 6: // enhanced packet
		if len(b) < 20 {
			return Packet{}, false, errors.New("short enhanced packet")
		}
		id := pr.bo.Uint32(b)
		ts := uint64(pr.bo.Uint32(b[4:]))<<32 | uint64(pr.bo.Uint32(b[8:]))
		capLen, origLen := pr.bo.Uint32(b[12:]), pr.bo.Uint32(b[16:])
		if uint64(capLen) > uint64(len(b)-20) {
			return Packet{}, false, fmt.Errorf("captured length %d overruns its block", capLen)
		}
		if int(id) >= len(pr.ifaces) {
			return Packet{}, false, fmt.Errorf("packet on interface %d, which was never described", id)
		}
		ifc := pr.ifaces[id]
		return Packet{Time: ifc.time(ts), LinkType: ifc.link, Data: b[20 : 20+capLen], Truncated: capLen < origLen}, true, nil
	case 3: // simple packet: interface 0, no timestamp
		if len(b) < 4 {
			return Packet{}, false, errors.New("short simple packet")
		}
		if len(pr.ifaces) == 0 {
			return Packet{}, false, errors.New("simple packet with no interface described")
		}
		origLen := pr.bo.Uint32(b)
		data := b[4:]
		if uint64(origLen) < uint64(len(data)) {
			data = data[:origLen] // the rest is padding
		}
		return Packet{LinkType: pr.ifaces[0].link, Data: data, Truncated: uint64(len(data)) < uint64(origLen)}, true, nil
	case 2: // packet, obsolete
		if len(b) < 20 {
			return Packet{}, false, errors.New("short packet block")
		}
		id := pr.bo.Uint16(b)
		ts := uint64(pr.bo.Uint32(b[4:]))<<32 | uint64(pr.bo.Uint32(b[8:]))
		capLen, origLen := pr.bo.Uint32(b[12:]), pr.bo.Uint32(b[16:])
		if uint64(capLen) > uint64(len(b)-20) {
			return Packet{}, false, fmt.Errorf("captured length %d overruns its block", capLen)
		}
		if int(id) >= len(pr.ifaces) {
			return Packet{}, false, fmt.Errorf("packet on interface %d, which was never described", id)
		}
		ifc := pr.ifaces[id]
		return Packet{Time: ifc.time(ts), LinkType: ifc.link, Data: b[20 : 20+capLen], Truncated: capLen < origLen}, true, nil
	}
	return Packet{}, false, nil // statistics, name resolution, custom: not needed
}

// options walks a pcapng option list, stopping at opt_endofopt or at the
// first option that overruns the block.
func (pr *Reader) options(b []byte) func(func(uint16, []byte) bool) {
	return func(yield func(uint16, []byte) bool) {
		for len(b) >= 4 {
			code, n := pr.bo.Uint16(b), int(pr.bo.Uint16(b[2:]))
			if code == 0 || 4+n > len(b) {
				return
			}
			if !yield(code, b[4:4+n]) {
				return
			}
			b = b[min(len(b), 4+(n+3)&^3):]
		}
	}
}

func (ifc iface) time(ts uint64) time.Time {
	var sec, ns uint64
	if ifc.pow2 {
		sec = ts >> ifc.exp
		ns = (ts & (1<<ifc.exp - 1)) * 1e9 >> ifc.exp
	} else {
		div := uint64(1)
		for range ifc.exp {
			div *= 10
		}
		sec = ts / div
		rem := ts % div
		if ifc.exp <= 9 {
			for range 9 - ifc.exp {
				rem *= 10
			}
		} else {
			for range ifc.exp - 9 {
				rem /= 10
			}
		}
		ns = rem
	}
	return time.Unix(int64(sec), int64(ns)).UTC()
}

func (pr *Reader) read(b []byte) error {
	n, err := io.ReadFull(pr.r, b)
	pr.off += int64(n)
	return unexpected(err)
}

// bytes reads n bytes into the reused buffer.
func (pr *Reader) bytes(n int) ([]byte, error) {
	if cap(pr.buf) < n {
		pr.buf = make([]byte, n)
	}
	b := pr.buf[:n]
	return b, pr.read(b)
}

// unexpected makes a clean EOF mid-structure an ErrUnexpectedEOF.
func unexpected(err error) error {
	if errors.Is(err, io.EOF) {
		return io.ErrUnexpectedEOF
	}
	return err
}
