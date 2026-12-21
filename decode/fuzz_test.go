package decode

import (
	"testing"

	"github.com/jp2195/flowsvc/internal/corpus/seeds"
)

// seedDatagrams is one datagram of every shape the other tests build, the
// starting corpus for FuzzDecode. A template datagram comes before the data
// that needs it, so the fuzzer starts from inputs that reach the data path.
func seedDatagrams() [][]byte {
	rec := v5Record{src: ip4("198.51.100.7"), dst: ip4("203.0.113.9"), nextHop: ip4("192.0.2.254"), proto: 6}
	hdr := ethernet(etherTypeIPv4, []uint16{100},
		ipv4Header(6, 0, ip4("198.51.100.7"), ip4("203.0.113.9"), 0, tcpHeader(1, 2, 0x18)))
	ipfixTmpl := templateRecord(300,
		tfield{id: IESourceIPv6Address, length: 16},
		tfield{id: 9, length: 0xffff, enterprise: docPEN})
	return [][]byte{
		netflowV5(100, rec, rec),
		netflowV9(5, set(0, v9Template), set(256, v9Data(1))),
		netflowV9(5, set(256, v9Data(2))),
		ipfix(8, set(2, ipfixTmpl), set(300, wbuf{}.raw(ip6("2001:db8::7")).u8(2).raw([]byte("hi")))),
		ipfix(8, set(3, ipfixOptionsTemplate(400, []tfield{{id: 302, length: 4}}, []tfield{{id: 305, length: 4}})),
			set(400, wbuf{}.u32(1).u32(1000))),
		sflowDatagram(ip4("192.0.2.9"), 3,
			sflowFlowSample(512, 10, 20, sflowRawHeader(sflowHeaderEthernet, 1518, hdr),
				sflowExtSwitch(100, 200), sflowExtGateway(ip4("203.0.113.254"), 64496, 0, 0, 64511)),
			sflowCounterSample()),
		sflowDatagram(ip4("192.0.2.9"), 0, expandedSampleClaiming(1, sflowExtSwitch(1, 2))),
	}
}

// FuzzDecode feeds arbitrary datagrams through one Decoder, which keeps its
// templates between inputs as it would in production. Decode must never
// panic, must return records only without an error, and every field it
// returns must have a value no longer than the datagram that produced it
// plus the few bytes this package encodes itself.
func FuzzDecode(f *testing.F) {
	for _, s := range seedDatagrams() {
		f.Add(s)
	}
	// Real exporters' datagrams, from the capture corpus.
	corpus, err := seeds.Datagrams()
	if err != nil {
		f.Fatal(err)
	}
	for _, d := range corpus {
		f.Add(d.Payload)
	}
	d := NewDecoder(NewTemplates())
	f.Fuzz(func(t *testing.T, data []byte) {
		p, err := d.Decode(exporterA, data)
		if err != nil {
			if p != nil {
				t.Fatalf("an error came with a packet: %v", err)
			}
			return
		}
		for _, r := range p.Records {
			for _, fl := range r.Fields {
				if len(fl.Value) > len(data)+8 {
					t.Fatalf("field %d has %d bytes from a %d-byte datagram", fl.ID, len(fl.Value), len(data))
				}
			}
		}
	})
}

// FuzzParseHeader: any sampled header, under any header protocol, parses
// without panicking, and addresses come back at their family's width.
func FuzzParseHeader(f *testing.F) {
	f.Add(uint32(sflowHeaderEthernet), ethernet(etherTypeIPv4, []uint16{1},
		ipv4Header(6, 0, ip4("198.51.100.7"), ip4("203.0.113.9"), 0, tcpHeader(1, 2, 0))))
	f.Add(uint32(sflowHeaderIPv6), ipv6Header(0, 0, ip6("2001:db8::1"), ip6("2001:db8::2"),
		append(wbuf{}.u8(17).u8(0).raw(make([]byte, 6)), udpHeader(1, 2)...)))
	f.Add(uint32(sflowHeaderEthernet), ethernet(etherTypeMPLSU, nil,
		append(wbuf{}.u32(1<<8), ipv4Header(17, 0, ip4("198.51.100.7"), ip4("203.0.113.9"), 0, udpHeader(1, 2))...)))
	f.Fuzz(func(t *testing.T, protocol uint32, data []byte) {
		var h header
		parseHeader(protocol, data, &h)
		switch h.ipVersion {
		case 4:
			if len(h.src) != 4 || len(h.dst) != 4 {
				t.Fatalf("IPv4 addresses of %d and %d bytes", len(h.src), len(h.dst))
			}
		case 6:
			if len(h.src) != 16 || len(h.dst) != 16 {
				t.Fatalf("IPv6 addresses of %d and %d bytes", len(h.src), len(h.dst))
			}
		case 0:
			if h.hasPorts || h.hasICMP {
				t.Fatal("transport fields without an IP header")
			}
		}
	})
}
