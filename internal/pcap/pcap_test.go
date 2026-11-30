package pcap

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// These two files were built field by field from the libpcap and pcapng
// specifications with Python's struct module, not with this package, so a
// reader and writer that share a misreading cannot pass them together.
//
// ngFixture: little-endian pcapng; section header; an interface on raw IP
// with if_tsresol 9 (nanoseconds); one enhanced packet at
// 1700000000.5 s holding 192.0.2.1:5000 -> 198.51.100.2:2055 "hi"; then a
// block of an unknown type, which must be skipped.
const ngFixture = "0a0d0d0a1c0000004d3c2b1a01000000ffffffffffffffff1c000000" +
	"0100000020000000650000000000040009000100090000000000000020000000" +
	"060000004000000000000000fe9c97170065f7531e0000001e000000" +
	"4500001e1234400040110000c0000201c633640213880807000a00006869000040000000" +
	"ad0b0000100000006162636410000000"

// pcapFixture: big-endian libpcap, microseconds, Linux cooked (SLL) link;
// one record at 1700000001.25 s holding 203.0.113.9:40000 ->
// 198.51.100.2:4739 "xyz".
const pcapFixture = "a1b2c3d40002000400000000000000000000ffff00000071" +
	"6553f1010003d0900000002f0000002f000000" +
	"010006020000000001000008004500001f1234400040110000cb007109c63364029c401283000b000078797a"

func mustHex(t *testing.T, s string) []byte {
	t.Helper()
	b, err := hex.DecodeString(s)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// readAll returns every datagram in a file, payloads copied.
func readAll(t *testing.T, file []byte) ([]Datagram, *Decoder) {
	t.Helper()
	r, err := NewReader(bytes.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	d := NewDecoder()
	var out []Datagram
	for {
		p, err := r.Next()
		if errors.Is(err, io.EOF) {
			return out, d
		}
		if err != nil {
			t.Fatal(err)
		}
		if dg, ok := d.Decode(p); ok {
			dg.Payload = bytes.Clone(dg.Payload)
			out = append(out, dg)
		}
	}
}

func TestSpecFixtures(t *testing.T) {
	for _, tc := range []struct {
		name, file string
		want       Datagram
	}{
		{"pcapng", ngFixture, Datagram{
			Time: time.Unix(1700000000, 500_000_000).UTC(),
			Src:  netip.MustParseAddrPort("192.0.2.1:5000"), Dst: netip.MustParseAddrPort("198.51.100.2:2055"),
			Payload: []byte("hi"),
		}},
		{"libpcap big-endian SLL", pcapFixture, Datagram{
			Time: time.Unix(1700000001, 250_000_000).UTC(),
			Src:  netip.MustParseAddrPort("203.0.113.9:40000"), Dst: netip.MustParseAddrPort("198.51.100.2:4739"),
			Payload: []byte("xyz"),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, _ := readAll(t, mustHex(t, tc.file))
			if len(got) != 1 {
				t.Fatalf("got %d datagrams, want 1", len(got))
			}
			g := got[0]
			if !g.Time.Equal(tc.want.Time) || g.Src != tc.want.Src || g.Dst != tc.want.Dst || !bytes.Equal(g.Payload, tc.want.Payload) {
				t.Errorf("got %v %v -> %v %q, want %v %v -> %v %q", g.Time, g.Src, g.Dst, g.Payload,
					tc.want.Time, tc.want.Src, tc.want.Dst, tc.want.Payload)
			}
		})
	}
}

// TestWriterRoundTrip: what Writer writes, Reader reads back, IPv4 and
// IPv6, to the nanosecond.
func TestWriterRoundTrip(t *testing.T) {
	var buf bytes.Buffer
	w, err := NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 11, 30, 12, 0, 0, 123456789, time.UTC)
	in := []Datagram{
		{t0, netip.MustParseAddrPort("192.0.2.7:1234"), netip.MustParseAddrPort("198.51.100.1:2055"), []byte("v4")},
		{t0.Add(time.Second), netip.MustParseAddrPort("[2001:db8::7]:1234"), netip.MustParseAddrPort("[2001:db8::1]:4739"), bytes.Repeat([]byte{0xab}, 1400)},
	}
	for _, dg := range in {
		if err := w.WriteUDP(dg.Time, dg.Src, dg.Dst, dg.Payload); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := readAll(t, buf.Bytes())
	if len(got) != len(in) {
		t.Fatalf("got %d datagrams, want %d", len(got), len(in))
	}
	for i := range in {
		if !got[i].Time.Equal(in[i].Time) || got[i].Src != in[i].Src || got[i].Dst != in[i].Dst || !bytes.Equal(got[i].Payload, in[i].Payload) {
			t.Errorf("datagram %d: got %+v", i, got[i])
		}
	}
	if _, err := UDPFrame(nil, in[0].Src, in[1].Dst, nil); err == nil {
		t.Error("mixed IP versions accepted")
	}
}

// ngFile builds a pcapng section in either byte order.
type ngFile struct {
	bo  binary.AppendByteOrder
	buf bytes.Buffer
}

func (f *ngFile) block(typ uint32, body []byte) {
	for len(body)%4 != 0 {
		body = append(body, 0)
	}
	n := uint32(12 + len(body))
	f.buf.Write(f.bo.AppendUint32(nil, typ))
	f.buf.Write(f.bo.AppendUint32(nil, n))
	f.buf.Write(body)
	f.buf.Write(f.bo.AppendUint32(nil, n))
}

func (f *ngFile) shb() {
	b := f.bo.AppendUint32(nil, ngBOM)
	b = f.bo.AppendUint16(b, 1)
	b = f.bo.AppendUint16(b, 0)
	b = f.bo.AppendUint64(b, ^uint64(0))
	// The SHB type is the same in both orders; its length is not.
	f.block(ngSHB, b)
}

func (f *ngFile) idb(link uint16, tsresol int) {
	b := f.bo.AppendUint16(nil, link)
	b = f.bo.AppendUint16(b, 0)
	b = f.bo.AppendUint32(b, 0)
	if tsresol >= 0 {
		b = f.bo.AppendUint16(b, 9)
		b = f.bo.AppendUint16(b, 1)
		b = append(b, byte(tsresol), 0, 0, 0)
	}
	f.block(1, b)
}

func (f *ngFile) epb(iface uint32, ts uint64, data []byte, origLen int) {
	b := f.bo.AppendUint32(nil, iface)
	b = f.bo.AppendUint32(b, uint32(ts>>32))
	b = f.bo.AppendUint32(b, uint32(ts))
	b = f.bo.AppendUint32(b, uint32(len(data)))
	b = f.bo.AppendUint32(b, uint32(origLen))
	f.block(6, append(b, data...))
}

func frame(t *testing.T, src, dst, payload string) []byte {
	t.Helper()
	f, err := UDPFrame(nil, netip.MustParseAddrPort(src), netip.MustParseAddrPort(dst), []byte(payload))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// TestPcapngSections: both byte orders, timestamp resolutions, several
// interfaces, a simple packet block, truncated packets, and a second
// section that starts its interfaces over.
func TestPcapngSections(t *testing.T) {
	eth := frame(t, "192.0.2.1:1", "198.51.100.1:2055", "a")
	raw := eth[14:]
	var f ngFile
	f.bo = binary.BigEndian
	f.shb()
	f.idb(LinkEthernet, -1)             // microseconds, the default
	f.idb(LinkRaw, 0x80|10)             // 2^-10 s
	f.epb(0, 1_500_000, eth, len(eth))  // 1.5 s
	f.epb(1, 3*1024+512, raw, len(raw)) // 3.5 s
	f.epb(0, 0, eth[:20], len(eth))     // truncated by the snap length
	f.bo = binary.LittleEndian
	f.shb()
	f.idb(LinkRaw, 3) // milliseconds
	f.epb(0, 4250, raw, len(raw))
	f.block(3, append(f.bo.AppendUint32(nil, uint32(len(raw))), raw...)) // simple packet

	got, d := readAll(t, f.buf.Bytes())
	wantTimes := []time.Duration{1500 * time.Millisecond, 3500 * time.Millisecond, 4250 * time.Millisecond, 0}
	if len(got) != len(wantTimes) {
		t.Fatalf("got %d datagrams, want %d (stats %+v)", len(got), len(wantTimes), d.Stats())
	}
	for i, w := range wantTimes {
		if i == 3 {
			if !got[i].Time.IsZero() {
				t.Errorf("simple packet time %v, want none", got[i].Time)
			}
			continue
		}
		if g := got[i].Time.Sub(time.Unix(0, 0)); g != w {
			t.Errorf("datagram %d at %v, want %v", i, g, w)
		}
		if string(got[i].Payload) != "a" {
			t.Errorf("datagram %d payload %q", i, got[i].Payload)
		}
	}
	if s := d.Stats(); s.Truncated != 1 {
		t.Errorf("truncated %d, want 1", s.Truncated)
	}
}

func TestPcapngErrors(t *testing.T) {
	good := func() *ngFile {
		f := &ngFile{bo: binary.LittleEndian}
		f.shb()
		return f
	}
	for name, build := range map[string]func() []byte{
		"packet on an undescribed interface": func() []byte {
			f := good()
			f.epb(0, 0, []byte{1}, 1)
			return f.buf.Bytes()
		},
		"length not a multiple of 4": func() []byte {
			f := good()
			f.buf.Write([]byte{1, 0, 0, 0, 13, 0, 0, 0})
			return f.buf.Bytes()
		},
		"oversized block": func() []byte {
			f := good()
			f.buf.Write([]byte{1, 0, 0, 0, 0, 0, 0, 0x40})
			return f.buf.Bytes()
		},
		"captured length overruns the block": func() []byte {
			f := good()
			f.idb(LinkRaw, -1)
			b := f.bo.AppendUint32(nil, 0)
			b = append(b, make([]byte, 8)...)
			b = f.bo.AppendUint32(b, 1000)
			b = f.bo.AppendUint32(b, 1000)
			f.block(6, b)
			return f.buf.Bytes()
		},
		"cut off mid-block": func() []byte {
			f := good()
			f.idb(LinkRaw, -1)
			return f.buf.Bytes()[:f.buf.Len()-3]
		},
		"bad byte-order magic": func() []byte {
			f := good()
			b := f.buf.Bytes()
			copy(b[8:12], []byte{1, 2, 3, 4})
			return b
		},
	} {
		t.Run(name, func(t *testing.T) {
			r, err := NewReader(bytes.NewReader(build()))
			if err == nil {
				for {
					if _, err = r.Next(); err != nil {
						break
					}
				}
			}
			if err == nil || errors.Is(err, io.EOF) {
				t.Fatalf("read to the end without an error")
			}
		})
	}
}

func TestLibpcapErrors(t *testing.T) {
	if _, err := NewReader(strings.NewReader("not a capture at all, clearly")); err == nil {
		t.Error("garbage accepted")
	}
	var buf bytes.Buffer
	w, _ := NewWriter(&buf)
	_ = w.WriteFrame(time.Unix(1, 0), make([]byte, 40))
	b := buf.Bytes()
	r, _ := NewReader(bytes.NewReader(b[:len(b)-1]))
	if _, err := r.Next(); err == nil || errors.Is(err, io.EOF) {
		t.Errorf("record cut short: err %v", err)
	}
	binary.LittleEndian.PutUint32(b[24+8:], maxRecord+1)
	r, _ = NewReader(bytes.NewReader(b))
	if _, err := r.Next(); err == nil || errors.Is(err, io.EOF) {
		t.Errorf("oversized record: err %v", err)
	}
}

// TestLinkTypes: the same datagram behind every link layer decoded.
func TestLinkTypes(t *testing.T) {
	eth := frame(t, "192.0.2.1:7", "198.51.100.1:2055", "payload")
	ip := eth[14:]
	vlan := append(append(append([]byte{}, eth[:12]...), 0x81, 0x00, 0, 10, 0x88, 0xa8, 0, 20, 0x08, 0x00), ip...)
	padded := append(append([]byte{}, eth...), make([]byte, 20)...) // Ethernet minimum-size padding
	sll := append(append(make([]byte, 14), 0x08, 0x00), ip...)
	sll2 := append(append([]byte{0x08, 0x00}, make([]byte, 18)...), ip...)
	null := append([]byte{2, 0, 0, 0}, ip...)
	v6 := frame(t, "[2001:db8::1]:7", "[2001:db8::2]:2055", "payload")
	for name, p := range map[string]Packet{
		"ethernet":      {LinkType: LinkEthernet, Data: eth},
		"two VLAN tags": {LinkType: LinkEthernet, Data: vlan},
		"padded":        {LinkType: LinkEthernet, Data: padded},
		"linux sll":     {LinkType: LinkSLL, Data: sll},
		"linux sll2":    {LinkType: LinkSLL2, Data: sll2},
		"bsd null":      {LinkType: LinkNull, Data: null},
		"openbsd loop":  {LinkType: LinkLoop, Data: null},
		"raw":           {LinkType: LinkRaw, Data: ip},
		"ipv4":          {LinkType: LinkIPv4, Data: ip},
		"ipv6 ethernet": {LinkType: LinkEthernet, Data: v6},
		"ipv6 raw":      {LinkType: LinkIPv6, Data: v6[14:]},
	} {
		t.Run(name, func(t *testing.T) {
			dg, ok := NewDecoder().Decode(p)
			if !ok || string(dg.Payload) != "payload" || dg.Dst.Port() != 2055 {
				t.Fatalf("got %v %+v", ok, dg)
			}
		})
	}
	d := NewDecoder()
	arp := append(append([]byte{}, eth[:12]...), 0x08, 0x06)
	tcp := append([]byte{}, ip...)
	tcp[9] = 6
	for _, p := range []Packet{
		{LinkType: 147, Data: eth},               // a user link type
		{LinkType: LinkEthernet, Data: arp},      // not IP
		{LinkType: LinkRaw, Data: tcp},           // not UDP
		{LinkType: LinkEthernet, Data: eth[:30]}, // IP header cut short
		{LinkType: LinkEthernet, Data: eth[:40]}, // shorter than its total length
	} {
		if _, ok := d.Decode(p); ok {
			t.Errorf("decoded %+v", p)
		}
	}
	if s := d.Stats(); s.UnknownLink != 1 || s.NotUDP != 2 || s.Malformed != 1 || s.Truncated != 1 {
		t.Errorf("stats %+v", s)
	}
}

// ipv4Fragments splits a UDP datagram (header and payload) into IPv4
// fragments of at most size bytes of data each.
func ipv4Fragments(t *testing.T, udp []byte, id uint16, size int) [][]byte {
	t.Helper()
	var out [][]byte
	for off := 0; off < len(udp); off += size {
		end := min(off+size, len(udp))
		h := []byte{0x45, 0, 0, 0, byte(id >> 8), byte(id), 0, 0, 64, 17, 0, 0, 192, 0, 2, 1, 198, 51, 100, 1}
		binary.BigEndian.PutUint16(h[2:], uint16(20+end-off))
		ff := uint16(off / 8)
		if end < len(udp) {
			ff |= 0x2000
		}
		binary.BigEndian.PutUint16(h[6:], ff)
		out = append(out, append(h, udp[off:end]...))
	}
	return out
}

func udpSegment(payload []byte) []byte {
	b := []byte{0x13, 0x88, 0x08, 0x07, 0, 0, 0, 0}
	binary.BigEndian.PutUint16(b[4:], uint16(8+len(payload)))
	return append(b, payload...)
}

func TestIPv4Reassembly(t *testing.T) {
	payload := make([]byte, 4000)
	for i := range payload {
		payload[i] = byte(i * 7)
	}
	frags := ipv4Fragments(t, udpSegment(payload), 42, 1480)
	if len(frags) != 3 {
		t.Fatalf("%d fragments", len(frags))
	}
	d := NewDecoder()
	// Out of order, with the middle one sent twice.
	for i, f := range [][]byte{frags[2], frags[1], frags[1], frags[0]} {
		dg, ok := d.Decode(Packet{LinkType: LinkRaw, Data: f})
		if i < 3 {
			if ok {
				t.Fatalf("datagram complete after %d fragments", i+1)
			}
			continue
		}
		if !ok || !bytes.Equal(dg.Payload, payload) || dg.Dst.Port() != 2055 {
			t.Fatalf("reassembled %v, %d bytes", ok, len(dg.Payload))
		}
	}
	if s := d.Stats(); s.Fragments != 4 || s.Reassembled != 1 || d.Pending() != 0 {
		t.Errorf("stats %+v pending %d", s, d.Pending())
	}

	// A datagram missing its middle stays pending and returns nothing.
	d = NewDecoder()
	for _, f := range [][]byte{frags[0], frags[2]} {
		if _, ok := d.Decode(Packet{LinkType: LinkRaw, Data: f}); ok {
			t.Fatal("incomplete datagram returned")
		}
	}
	if d.Pending() != 1 {
		t.Errorf("pending %d, want 1", d.Pending())
	}
}

// TestReassemblyBounds: stray fragments cannot grow the decoder without
// bound, and a last fragment placed before others cannot panic it.
func TestReassemblyBounds(t *testing.T) {
	frags := ipv4Fragments(t, udpSegment(make([]byte, 3000)), 0, 1480)
	d := NewDecoder()
	for id := range maxPendingDatagrams + 10 {
		f := bytes.Clone(frags[0])
		binary.BigEndian.PutUint16(f[4:], uint16(id))
		d.Decode(Packet{LinkType: LinkRaw, Data: f})
	}
	if d.Pending() != maxPendingDatagrams || d.Stats().FragmentsLost != 10 {
		t.Errorf("pending %d lost %d", d.Pending(), d.Stats().FragmentsLost)
	}

	// A "last" fragment at offset 8 after one reaching offset 1488.
	d = NewDecoder()
	d.Decode(Packet{LinkType: LinkRaw, Data: frags[0]})
	last := bytes.Clone(frags[1][:28])
	binary.BigEndian.PutUint16(last[2:], 28)
	binary.BigEndian.PutUint16(last[6:], 1) // offset 8, no more fragments
	d.Decode(Packet{LinkType: LinkRaw, Data: last})
	late := bytes.Clone(frags[1])
	binary.BigEndian.PutUint16(late[6:], uint16(3000/8)) // past the end
	d.Decode(Packet{LinkType: LinkRaw, Data: late})
}

func TestIPv6ExtensionsAndFragments(t *testing.T) {
	payload := bytes.Repeat([]byte("ipfix!"), 500)
	udp := udpSegment(payload)
	src, dst := netip.MustParseAddr("2001:db8::1").As16(), netip.MustParseAddr("2001:db8::2").As16()
	packet := func(chain []byte, rest []byte) []byte {
		h := []byte{0x60, 0, 0, 0, 0, 0, chain[0], 64}
		h = append(append(h, src[:]...), dst[:]...)
		body := append(append([]byte{}, chain[1:]...), rest...)
		binary.BigEndian.PutUint16(h[4:], uint16(len(body)))
		return append(h, body...)
	}
	// A hop-by-hop header, then a fragment header, then UDP.
	hop := []byte{44, 0, 0, 0, 0, 0, 0, 0}
	frag := func(off int, more bool) []byte {
		v := uint16(off/8) << 3
		if more {
			v |= 1
		}
		return []byte{17, 0, byte(v >> 8), byte(v), 0, 0, 0, 99}
	}
	d := NewDecoder()
	first := packet(append(append([]byte{0}, hop...), frag(0, true)...), udp[:1600])
	second := packet(append(append([]byte{0}, hop...), frag(1600, false)...), udp[1600:])
	if _, ok := d.Decode(Packet{LinkType: LinkIPv6, Data: first}); ok {
		t.Fatal("first fragment returned a datagram")
	}
	dg, ok := d.Decode(Packet{LinkType: LinkIPv6, Data: second})
	if !ok || !bytes.Equal(dg.Payload, payload) || dg.Src.Addr() != netip.AddrFrom16(src) {
		t.Fatalf("got %v, %d bytes from %v", ok, len(dg.Payload), dg.Src)
	}
}

// FuzzDecode: no input makes the reader or the decoder panic, loop or
// allocate past its bounds.
func FuzzDecode(f *testing.F) {
	f.Add(mustHexF(ngFixture))
	f.Add(mustHexF(pcapFixture))
	var buf bytes.Buffer
	w, _ := NewWriter(&buf)
	_ = w.WriteUDP(time.Unix(1, 0), netip.MustParseAddrPort("192.0.2.1:1"), netip.MustParseAddrPort("198.51.100.1:2"), []byte("x"))
	f.Add(buf.Bytes())
	f.Fuzz(func(t *testing.T, b []byte) {
		r, err := NewReader(bytes.NewReader(b))
		if err != nil {
			return
		}
		d := NewDecoder()
		for range 10000 {
			p, err := r.Next()
			if err != nil {
				return
			}
			d.Decode(p)
		}
	})
}

func mustHexF(s string) []byte {
	b, _ := hex.DecodeString(s)
	return b
}
