package flowgen

import (
	"net/netip"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/jp2195/flowsvc/decode"
	"github.com/jp2195/flowsvc/mapping"
	flowv1 "github.com/jp2195/flowsvc/proto/flow/v1"
)

// Addresses and AS numbers come from the documentation ranges (RFC 5737,
// RFC 3849, RFC 5398).

var (
	exporter = netip.MustParseAddr("192.0.2.1")
	now      = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
)

func flows() []Flow {
	return []Flow{
		{
			Src: netip.MustParseAddr("198.51.100.7"), Dst: netip.MustParseAddr("203.0.113.9"),
			NextHop: netip.MustParseAddr("192.0.2.254"),
			SrcPort: 51515, DstPort: 443, Proto: 6, TCPFlags: 0x1b, ToS: 0x28,
			Bytes: 4500, Packets: 3, Start: now.Add(-10 * time.Second), End: now.Add(-time.Second),
			InIf: 10, OutIf: 20, SrcAS: 64496, DstAS: 64511,
		},
		{
			Src: netip.MustParseAddr("2001:db8::1"), Dst: netip.MustParseAddr("2001:db8::2"),
			SrcPort: 5353, DstPort: 53, Proto: 17,
			Bytes: 120, Packets: 1, Start: now.Add(-2 * time.Second), End: now.Add(-2 * time.Second),
			InIf: 11, OutIf: 21,
		},
	}
}

func a16(a netip.Addr) []byte {
	if !a.IsValid() || a.IsUnspecified() {
		return nil
	}
	b := a.As16()
	return b[:]
}

// want is what the mapper should produce for f from a 1-in-100 exporter.
func want(f Flow, ft flowv1.FlowType) *flowv1.FlowRecord {
	r := &flowv1.FlowRecord{
		FlowType:        ft,
		TimeFlowStartNs: uint64(f.Start.UnixNano()), TimeFlowEndNs: uint64(f.End.UnixNano()),
		TimeReceivedNs: uint64(now.UnixNano()),
		Bytes:          f.Bytes * 100, Packets: f.Packets * 100, SamplingRate: 100,
		SrcAddr: a16(f.Src), DstAddr: a16(f.Dst), NextHop: a16(f.NextHop),
		SrcPort: uint32(f.SrcPort), DstPort: uint32(f.DstPort), Proto: uint32(f.Proto),
		TcpFlags: uint32(f.TCPFlags), IpTos: uint32(f.ToS),
		InIf: f.InIf, OutIf: f.OutIf, SrcAs: f.SrcAS, DstAs: f.DstAS,
		Etype: 0x0800,
	}
	if f.Src.Is6() {
		r.Etype = 0x86dd
	}
	return r
}

// TestRoundTrip encodes flows with each protocol and decodes and maps them
// with the collector's own packages: every field comes back, scaled by the
// sampling rate the exporter announced.
func TestRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    Protocol
		ft   flowv1.FlowType
		n    int // flows that survive: v5 carries no IPv6
	}{
		{"IPFIX", IPFIX, flowv1.FlowType_FLOW_TYPE_IPFIX, 2},
		{"NetFlow v9", NetFlowV9, flowv1.FlowType_FLOW_TYPE_NETFLOW_V9, 2},
		{"NetFlow v5", NetFlowV5, flowv1.FlowType_FLOW_TYPE_NETFLOW_V5, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := &Exporter{Protocol: tc.p, Domain: 5, SamplingInterval: 100}
			templates := decode.NewTemplates()
			sampling := mapping.NewSampling(nil)
			d := decode.NewDecoder(templates)
			m := mapping.New(sampling)

			if tmpl := e.Templates(now); tmpl != nil {
				p, err := d.Decode(exporter, tmpl)
				if err != nil {
					t.Fatalf("templates: %v", err)
				}
				sampling.Learn(exporter, p.ObservationDomain, p.Options)
			}
			var got []*flowv1.FlowRecord
			for _, dg := range e.Data(now, flows(), 20) {
				p, err := d.Decode(exporter, dg)
				if err != nil {
					t.Fatalf("data: %v", err)
				}
				if p.TemplatesMissing != 0 {
					t.Fatalf("%d data sets without their template", p.TemplatesMissing)
				}
				for i := range p.Records {
					var r flowv1.FlowRecord
					m.Map(&r, p, &p.Records[i], exporter, uint64(now.UnixNano()))
					got = append(got, &r)
				}
			}
			if len(got) != tc.n {
				t.Fatalf("%d records, want %d", len(got), tc.n)
			}
			for i, r := range got {
				w := want(flows()[i], tc.ft)
				if tc.p == NetFlowV5 {
					// v5 times are milliseconds of uptime, and its header
					// carries nanoseconds of export time.
					w.TimeFlowStartNs = uint64(flows()[i].Start.Truncate(time.Millisecond).UnixNano())
					w.TimeFlowEndNs = uint64(flows()[i].End.Truncate(time.Millisecond).UnixNano())
				}
				if !proto.Equal(r, w) {
					t.Errorf("flow %d:\n got %v\nwant %v", i, r, w)
				}
			}
		})
	}
}

func TestSequenceNumbers(t *testing.T) {
	e := &Exporter{Protocol: IPFIX}
	d := decode.NewDecoder(decode.NewTemplates())
	if _, err := d.Decode(exporter, e.Templates(now)); err != nil {
		t.Fatal(err)
	}
	dgs := e.Data(now, append(flows(), flows()...), 3) // 4 flows: datagrams of 3 and 1
	var seqs []uint32
	for _, dg := range dgs {
		p, err := d.Decode(exporter, dg)
		if err != nil {
			t.Fatal(err)
		}
		seqs = append(seqs, p.Sequence)
	}
	// IPFIX numbers data records: the second datagram starts after the 3.
	if len(seqs) != 2 || seqs[1]-seqs[0] != 3 {
		t.Errorf("sequence numbers %v, want the second 3 past the first", seqs)
	}
}
