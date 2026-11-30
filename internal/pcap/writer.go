package pcap

import (
	"encoding/binary"
	"errors"
	"io"
	"net/netip"
	"time"
)

// Writer writes a libpcap file of Ethernet frames, nanosecond timestamps,
// in little-endian order: what tcpdump -w writes on a typical host, and
// what tests and synthetic captures are built from.
type Writer struct {
	w   io.Writer
	buf []byte
}

// NewWriter writes the file header.
func NewWriter(w io.Writer) (*Writer, error) {
	h := make([]byte, 24)
	binary.LittleEndian.PutUint32(h, magicNano)
	binary.LittleEndian.PutUint16(h[4:], 2)
	binary.LittleEndian.PutUint16(h[6:], 4)
	binary.LittleEndian.PutUint32(h[16:], 65535) // snap length
	binary.LittleEndian.PutUint32(h[20:], LinkEthernet)
	if _, err := w.Write(h); err != nil {
		return nil, err
	}
	return &Writer{w: w}, nil
}

// WriteFrame writes one Ethernet frame, captured whole.
func (w *Writer) WriteFrame(t time.Time, frame []byte) error {
	h := make([]byte, 16)
	binary.LittleEndian.PutUint32(h, uint32(t.Unix()))
	binary.LittleEndian.PutUint32(h[4:], uint32(t.Nanosecond()))
	binary.LittleEndian.PutUint32(h[8:], uint32(len(frame)))
	binary.LittleEndian.PutUint32(h[12:], uint32(len(frame)))
	if _, err := w.w.Write(h); err != nil {
		return err
	}
	_, err := w.w.Write(frame)
	return err
}

// WriteUDP writes payload as one unfragmented UDP datagram from src to
// dst, both IPv4 or both IPv6. Checksums are left zero.
func (w *Writer) WriteUDP(t time.Time, src, dst netip.AddrPort, payload []byte) error {
	f, err := UDPFrame(w.buf[:0], src, dst, payload)
	if err != nil {
		return err
	}
	w.buf = f
	return w.WriteFrame(t, f)
}

// UDPFrame appends an Ethernet frame holding payload as one UDP datagram
// to b.
func UDPFrame(b []byte, src, dst netip.AddrPort, payload []byte) ([]byte, error) {
	s, d := src.Addr().Unmap(), dst.Addr().Unmap()
	if s.Is4() != d.Is4() {
		return nil, errors.New("pcap: source and destination are different IP versions")
	}
	udpLen := 8 + len(payload)
	if udpLen > 0xffff {
		return nil, errors.New("pcap: payload too large for one datagram")
	}
	b = append(b, 0x02, 0, 0, 0, 0, 2, 0x02, 0, 0, 0, 0, 1) // locally administered MACs
	if s.Is4() {
		b = binary.BigEndian.AppendUint16(b, 0x0800)
		b = append(b, 0x45, 0)
		b = binary.BigEndian.AppendUint16(b, uint16(20+udpLen))
		b = append(b, 0, 0, 0x40, 0, 64, 17, 0, 0) // id 0, don't fragment, TTL 64, UDP
		b = append(b, s.AsSlice()...)
		b = append(b, d.AsSlice()...)
	} else {
		b = binary.BigEndian.AppendUint16(b, 0x86dd)
		b = append(b, 0x60, 0, 0, 0)
		b = binary.BigEndian.AppendUint16(b, uint16(udpLen))
		b = append(b, 17, 64)
		b = append(b, s.AsSlice()...)
		b = append(b, d.AsSlice()...)
	}
	b = binary.BigEndian.AppendUint16(b, src.Port())
	b = binary.BigEndian.AppendUint16(b, dst.Port())
	b = binary.BigEndian.AppendUint16(b, uint16(udpLen))
	b = append(b, 0, 0)
	return append(b, payload...), nil
}
