package decode

import "testing"

// The benchmarks decode one datagram per protocol, reporting allocations
// and the cost per flow record. A datagram carries 20 records (sFlow: 10
// samples), close to what exporters send at a 1500-byte MTU.
//
// Allocations here are almost all GoFlow2's: its decoders build each set and
// record anew. This package's own work (field and value stores, the sFlow
// header parser) reuses its memory and allocates nothing once warm.

func benchDecode(b *testing.B, data []byte, wantRecords int) {
	d := NewDecoder(NewTemplates())
	p, err := d.Decode(exporterA, data)
	if err != nil || len(p.Records) != wantRecords {
		b.Fatalf("warm-up: %v, %d records", err, len(p.Records))
	}
	b.SetBytes(int64(len(data)))
	b.ReportAllocs()
	for b.Loop() {
		if _, err := d.Decode(exporterA, data); err != nil {
			b.Fatal(err)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/float64(b.N*wantRecords), "ns/flow")
}

func BenchmarkDecodeNetFlowV5(b *testing.B) {
	rec := v5Record{src: ip4("198.51.100.7"), dst: ip4("203.0.113.9"), nextHop: ip4("192.0.2.254"),
		pkts: 3, octets: 4500, srcPort: 51515, dstPort: 443, proto: 6}
	recs := make([]v5Record, 20)
	for i := range recs {
		recs[i] = rec
	}
	benchDecode(b, netflowV5(100, recs...), 20)
}

func BenchmarkDecodeNetFlowV9(b *testing.B) {
	sets := [][]byte{set(0, v9Template)}
	var data wbuf
	for range 20 {
		data = data.raw(v9Data(1))
	}
	sets = append(sets, set(256, data))
	benchDecode(b, netflowV9(5, sets...), 20)
}

func BenchmarkDecodeIPFIX(b *testing.B) {
	var data wbuf
	for range 20 {
		data = data.raw(v9Data(1))
	}
	benchDecode(b, ipfix(8, set(2, v9Template), set(256, data)), 20)
}

func BenchmarkDecodeSFlow(b *testing.B) {
	hdr := ethernet(etherTypeIPv4, []uint16{100},
		ipv4Header(6, 0, ip4("198.51.100.7"), ip4("203.0.113.9"), 0, tcpHeader(51515, 443, 0x18)))
	sample := sflowFlowSample(512, 10, 20, sflowRawHeader(sflowHeaderEthernet, 1518, hdr), sflowExtSwitch(100, 200))
	samples := make([][]byte, 10)
	for i := range samples {
		samples[i] = sample
	}
	benchDecode(b, sflowDatagram(ip4("192.0.2.9"), 0, samples...), 10)
}

// BenchmarkParseHeader is the part of the sFlow path this package owns.
func BenchmarkParseHeader(b *testing.B) {
	hdr := ethernet(etherTypeIPv4, []uint16{100},
		ipv4Header(6, 0, ip4("198.51.100.7"), ip4("203.0.113.9"), 0, tcpHeader(51515, 443, 0x18)))
	var h header
	b.ReportAllocs()
	for b.Loop() {
		parseHeader(sflowHeaderEthernet, hdr, &h)
	}
}
