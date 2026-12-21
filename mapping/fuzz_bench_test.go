package mapping

import (
	"net/netip"
	"testing"

	"github.com/jp2195/flowsvc/internal/corpus/seeds"

	"github.com/jp2195/flowsvc/decode"
	flowv1 "github.com/jp2195/flowsvc/proto/flow/v1"
)

// fieldsFrom splits fuzz input into fields: 2 bytes of element ID, 1 byte
// of length, then the value.
func fieldsFrom(data []byte) []decode.Field {
	var fs []decode.Field
	for len(data) >= 3 {
		id := uint16(data[0])<<8 | uint16(data[1])
		n := min(int(data[2]), len(data)-3)
		fs = append(fs, decode.Field{ID: id, Value: data[3 : 3+n]})
		data = data[3+n:]
	}
	return fs
}

// FuzzMap: any fields, under any protocol and header values, map without
// panicking, and addresses come out empty or 16 bytes.
func FuzzMap(f *testing.F) {
	// Every record real exporters sent, from the capture corpus, decoded
	// and written in fieldsFrom's form.
	corpus, err := seeds.Datagrams()
	if err != nil {
		f.Fatal(err)
	}
	dec := decode.NewDecoder(decode.NewTemplates())
	for _, d := range corpus {
		p, err := dec.Decode(netip.AddrFrom16(d.Src).Unmap(), d.Payload)
		if err != nil {
			continue
		}
		for _, r := range p.Records {
			var b []byte
			for _, fl := range r.Fields {
				v := fl.Value[:min(len(fl.Value), 255)]
				b = append(b, byte(fl.ID>>8), byte(fl.ID), byte(len(v)))
				b = append(b, v...)
			}
			f.Add(uint8(p.Protocol), p.ExportSecs, p.SysUptimeMs, b)
		}
	}
	f.Add(uint8(decode.ProtocolNetFlowV5), uint32(1_764_513_600), uint32(3_600_000),
		[]byte{0, 8, 4, 198, 51, 100, 7, 0, 22, 4, 0, 0, 1, 0, 0, 34, 4, 0, 0, 0, 100})
	f.Add(uint8(decode.ProtocolIPFIX), uint32(1), uint32(0),
		[]byte{0, 27, 16, 0x20, 0x01, 0x0d, 0xb8, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0, 156, 8, 0xff, 0xff, 0xff, 0xff, 0, 0, 0, 0})
	f.Add(uint8(decode.ProtocolSFlowV5), uint32(0), uint32(5),
		[]byte{0, 4, 1, 1, 0, 11, 2, 0x0b, 0x00, 0, 1, 9, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
	m := New(NewSampling(nil))
	var out flowv1.FlowRecord
	f.Fuzz(func(t *testing.T, proto uint8, exportSecs, uptime uint32, data []byte) {
		p := &decode.Packet{Protocol: decode.Protocol(proto), ExportSecs: exportSecs, SysUptimeMs: uptime}
		m.Map(&out, p, &decode.Record{Fields: fieldsFrom(data)}, exporter, received)
		for _, a := range [][]byte{out.SrcAddr, out.DstAddr, out.NextHop, out.BgpNextHop} {
			if len(a) != 0 && len(a) != 16 {
				t.Fatalf("address of %d bytes", len(a))
			}
		}
		if out.SamplingRate == 0 && len(out.ParseFlags) == 0 {
			t.Fatal("no sampling rate and no sampling_unknown flag")
		}
	})
}

// BenchmarkMap maps a typical IPFIX record into a reused FlowRecord. The
// mapper must allocate nothing once that record has grown.
func BenchmarkMap(b *testing.B) {
	m := New(NewSampling(nil))
	p := &decode.Packet{Protocol: decode.ProtocolIPFIX, ExportSecs: 1_764_513_600}
	rec := &decode.Record{Fields: []decode.Field{
		ip(ieSrcIPv4, "198.51.100.7"), ip(ieDstIPv4, "203.0.113.9"), ip(ieNextHopIPv4, "192.0.2.254"),
		u64(ieOctetDeltaCount, 4500), u64(iePacketDeltaCount, 3),
		u64(ieFlowStartMillis, 1_764_513_590_000), u64(ieFlowEndMillis, 1_764_513_599_000),
		u16(ieSrcPort, 51515), u16(ieDstPort, 443), u8(ieProtocolIdentifier, 6), u8(ieTCPControlBits, 0x1b),
		u32(ieIngressInterface, 10), u32(ieEgressInterface, 20), u32(ieBGPSrcAS, 64496), u32(ieBGPDstAS, 64511),
		u16(ieVlanID, 100), u8(ieFlowDirection, 0), u32(ieSamplingInterval, 1000),
	}}
	var out flowv1.FlowRecord
	m.Map(&out, p, rec, exporter, received)
	b.ReportAllocs()
	for b.Loop() {
		m.Map(&out, p, rec, exporter, received)
	}
}

func TestMapAllocatesNothingWarm(t *testing.T) {
	m := New(NewSampling(nil))
	p := &decode.Packet{Protocol: decode.ProtocolSFlowV5}
	rec := &decode.Record{Flags: decode.FlagHeaderTruncated, Fields: []decode.Field{
		ip(ieSrcIPv6, "2001:db8::1"), ip(ieDstIPv6, "2001:db8::2"), u32(ieOctetDeltaCount, 1),
	}}
	var out flowv1.FlowRecord
	m.Map(&out, p, rec, exporter, received)
	if n := testing.AllocsPerRun(100, func() { m.Map(&out, p, rec, exporter, received) }); n != 0 {
		t.Errorf("Map allocates %v times per record once warm, want 0", n)
	}
}
