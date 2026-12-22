package decode

import (
	"bytes"
	"errors"
	"net/netip"
	"testing"
	"time"
)

var (
	exporterA = netip.MustParseAddr("192.0.2.1")
	exporterB = netip.MustParseAddr("192.0.2.2")
)

// uint returns a field's value as an unsigned integer, the way a reduced-size
// IPFIX encoding is read.
func uint(f Field) uint64 {
	var v uint64
	for _, b := range f.Value {
		v = v<<8 | uint64(b)
	}
	return v
}

// want checks that rec carries every listed IANA element with that integer
// value.
func wantUints(t *testing.T, rec Record, want map[uint16]uint64) {
	t.Helper()
	for id, v := range want {
		f, ok := rec.Lookup(0, id)
		if !ok {
			t.Errorf("element %d missing", id)
			continue
		}
		if got := uint(f); got != v {
			t.Errorf("element %d = %d, want %d", id, got, v)
		}
	}
}

func wantBytes(t *testing.T, rec Record, id uint16, want []byte) {
	t.Helper()
	f, ok := rec.Lookup(0, id)
	if !ok {
		t.Errorf("element %d missing", id)
		return
	}
	if !bytes.Equal(f.Value, want) {
		t.Errorf("element %d = %x, want %x", id, f.Value, want)
	}
}

func wantAbsent(t *testing.T, rec Record, ids ...uint16) {
	t.Helper()
	for _, id := range ids {
		if f, ok := rec.Lookup(0, id); ok {
			t.Errorf("element %d present (%x), want absent", id, f.Value)
		}
	}
}

func mustDecode(t *testing.T, d *Decoder, exporter netip.Addr, data []byte) *Packet {
	t.Helper()
	p, err := d.Decode(exporter, data)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	return p
}

func TestNetFlowV5(t *testing.T) {
	d := NewDecoder(NewTemplates())
	rec := v5Record{
		src: ip4("198.51.100.7"), dst: ip4("203.0.113.9"), nextHop: ip4("192.0.2.254"),
		in: 10, out: 20, pkts: 3, octets: 4500, first: 120_000, last: 123_000,
		srcPort: 51515, dstPort: 443, tcpFlags: 0x1b, proto: 6, tos: 0x28,
		srcAS: 64496, dstAS: 64511, srcMask: 24, dstMask: 16,
	}
	// Mode bits 01 (deterministic) over an interval of 100.
	p := mustDecode(t, d, exporterA, netflowV5(0x4000|100, rec, rec))

	if p.Protocol != ProtocolNetFlowV5 || p.Sequence != 1000 || p.SysUptimeMs != 123_456 ||
		p.ExportSecs != 1_764_513_600 || p.ExportNsecs != 42 {
		t.Errorf("header = %+v", p)
	}
	if len(p.Records) != 2 {
		t.Fatalf("got %d records, want 2", len(p.Records))
	}
	r := p.Records[0]
	wantBytes(t, r, IESourceIPv4Address, ip4("198.51.100.7"))
	wantBytes(t, r, IEDestinationIPv4Address, ip4("203.0.113.9"))
	wantBytes(t, r, IEIPNextHopIPv4Address, ip4("192.0.2.254"))
	wantUints(t, r, map[uint16]uint64{
		IEIngressInterface: 10, IEEgressInterface: 20,
		IEPacketDeltaCount: 3, IEOctetDeltaCount: 4500,
		IEFlowStartSysUpTime: 120_000, IEFlowEndSysUpTime: 123_000,
		IESourceTransportPort: 51515, IEDestinationTransportPort: 443,
		IETCPControlBits: 0x1b, IEProtocolIdentifier: 6, IEIPClassOfService: 0x28,
		IEBGPSourceASNumber: 64496, IEBGPDestinationASNumber: 64511,
		IESourceIPv4PrefixLength: 24, IEDestinationIPv4PrefixLength: 16,
		IESamplingInterval: 100,
	})

	// An unsampled exporter (interval 0) gets no sampling element at all,
	// rather than one that says 0.
	p = mustDecode(t, d, exporterA, netflowV5(0, rec))
	wantAbsent(t, p.Records[0], IESamplingInterval)
}

// TestRecordsDoNotShareFields: a record's Fields is capped, so appending to
// it (as a careless caller might) cannot overwrite the next record's.
func TestRecordsDoNotShareFields(t *testing.T) {
	d := NewDecoder(NewTemplates())
	rec := v5Record{src: ip4("198.51.100.1"), dst: ip4("198.51.100.2"), nextHop: ip4("0.0.0.0"), srcPort: 1}
	rec2 := rec
	rec2.srcPort = 2
	p := mustDecode(t, d, exporterA, netflowV5(0, rec, rec2))
	_ = append(p.Records[0].Fields, Field{ID: IESourceTransportPort, Value: []byte{0xff, 0xff}})
	wantUints(t, p.Records[1], map[uint16]uint64{IESourceTransportPort: 2})
}

var v9Template = templateRecord(256,
	tfield{id: IESourceIPv4Address, length: 4},
	tfield{id: IEDestinationIPv4Address, length: 4},
	tfield{id: IEOctetDeltaCount, length: 8},
	tfield{id: IEPacketDeltaCount, length: 4},
	tfield{id: IESourceTransportPort, length: 2},
	tfield{id: IEDestinationTransportPort, length: 2},
	tfield{id: IEProtocolIdentifier, length: 1},
	tfield{id: IEFlowStartSysUpTime, length: 4},
	tfield{id: IEFlowEndSysUpTime, length: 4},
)

func v9Data(srcPort uint16) []byte {
	return wbuf{}.raw(ip4("198.51.100.7")).raw(ip4("203.0.113.9")).
		u32(0).u32(1_500_000). // 8-byte octet count
		u32(1000).u16(srcPort).u16(53).u8(17).u32(100_000).u32(110_000)
}

func TestNetFlowV9(t *testing.T) {
	d := NewDecoder(NewTemplates())
	p := mustDecode(t, d, exporterA, netflowV9(5, set(0, v9Template), set(256, v9Data(40000))))
	if p.Protocol != ProtocolNetFlowV9 || p.ObservationDomain != 5 || p.Sequence != 7 ||
		p.SysUptimeMs != 123_456 || p.ExportSecs != 1_764_513_600 {
		t.Errorf("header = %+v", p)
	}
	if len(p.Records) != 1 || p.TemplatesMissing != 0 {
		t.Fatalf("records = %d, templates missing = %d", len(p.Records), p.TemplatesMissing)
	}
	r := p.Records[0]
	wantBytes(t, r, IESourceIPv4Address, ip4("198.51.100.7"))
	wantUints(t, r, map[uint16]uint64{
		IEOctetDeltaCount: 1_500_000, IEPacketDeltaCount: 1000,
		IESourceTransportPort: 40000, IEDestinationTransportPort: 53, IEProtocolIdentifier: 17,
		IEFlowStartSysUpTime: 100_000, IEFlowEndSysUpTime: 110_000,
	})
}

// TestTemplateMissingThenArrives: data before its template is skipped and
// counted, not an error; once the template arrives the same data decodes.
func TestTemplateMissingThenArrives(t *testing.T) {
	d := NewDecoder(NewTemplates())
	p := mustDecode(t, d, exporterA, netflowV9(5, set(256, v9Data(1))))
	if len(p.Records) != 0 || p.TemplatesMissing != 1 {
		t.Fatalf("before the template: records = %d, templates missing = %d", len(p.Records), p.TemplatesMissing)
	}
	mustDecode(t, d, exporterA, netflowV9(5, set(0, v9Template)))
	p = mustDecode(t, d, exporterA, netflowV9(5, set(256, v9Data(1))))
	if len(p.Records) != 1 || p.TemplatesMissing != 0 {
		t.Fatalf("after the template: records = %d, templates missing = %d", len(p.Records), p.TemplatesMissing)
	}
}

// TestTemplatesAreKeyedByExporterAndShared: a template belongs to the exporter
// that sent it, and every Decoder sharing the store can use it.
func TestTemplatesAreKeyedByExporterAndShared(t *testing.T) {
	store := NewTemplates()
	d1, d2 := NewDecoder(store), NewDecoder(store)
	mustDecode(t, d1, exporterA, netflowV9(5, set(0, v9Template)))

	if p := mustDecode(t, d2, exporterA, netflowV9(5, set(256, v9Data(1)))); len(p.Records) != 1 {
		t.Errorf("another Decoder, same exporter: %d records, want 1", len(p.Records))
	}
	if p := mustDecode(t, d1, exporterB, netflowV9(5, set(256, v9Data(1)))); p.TemplatesMissing != 1 {
		t.Errorf("another exporter, same template ID: templates missing = %d, want 1", p.TemplatesMissing)
	}
	if p := mustDecode(t, d1, exporterA, netflowV9(6, set(256, v9Data(1)))); p.TemplatesMissing != 1 {
		t.Errorf("another source ID, same exporter: templates missing = %d, want 1", p.TemplatesMissing)
	}
}

// docPEN is the private enterprise number IANA reserves for documentation
// (RFC 5612).
const docPEN = 32473

func TestIPFIXEnterpriseAndVariableLength(t *testing.T) {
	d := NewDecoder(NewTemplates())
	tmpl := templateRecord(300,
		tfield{id: IESourceIPv6Address, length: 16},
		tfield{id: IEOctetDeltaCount, length: 4}, // reduced-size encoding
		tfield{id: 7, length: 2, enterprise: docPEN},
		tfield{id: 9, length: 0xffff, enterprise: docPEN},
	)
	data := wbuf{}.raw(ip6("2001:db8::7")).u32(9000).u16(0xbeef).
		u8(5).raw([]byte("hello")) // variable length: one length byte
	p := mustDecode(t, d, exporterA, ipfix(8, set(2, tmpl), set(300, data)))

	if p.Protocol != ProtocolIPFIX || p.ObservationDomain != 8 || p.Sequence != 99 || p.ExportSecs != 1_764_513_600 {
		t.Errorf("header = %+v", p)
	}
	if len(p.Records) != 1 {
		t.Fatalf("got %d records", len(p.Records))
	}
	r := p.Records[0]
	wantBytes(t, r, IESourceIPv6Address, ip6("2001:db8::7"))
	wantUints(t, r, map[uint16]uint64{IEOctetDeltaCount: 9000})

	f, ok := r.Lookup(docPEN, 7)
	if !ok || uint(f) != 0xbeef {
		t.Errorf("enterprise element 7 = %+v, %v; want 0xbeef with the enterprise bit cleared", f, ok)
	}
	if _, ok := r.Lookup(0, 7); ok {
		t.Error("enterprise element 7 also matched as IANA element 7")
	}
	if f, ok := r.Lookup(docPEN, 9); !ok || string(f.Value) != "hello" {
		t.Errorf("variable-length element = %q, %v; want hello", f.Value, ok)
	}
}

func TestIPFIXOptions(t *testing.T) {
	d := NewDecoder(NewTemplates())
	// The sampler options record an exporter sends to say how it samples:
	// scoped to a sampler ID (IE 302), carrying samplingPacketInterval (305),
	// plus one enterprise-specific option.
	tmpl := ipfixOptionsTemplate(400,
		[]tfield{{id: 302, length: 4}},
		[]tfield{{id: 305, length: 4}, {id: 5, length: 2, enterprise: docPEN}},
	)
	data := wbuf{}.u32(1).u32(1000).u16(7)
	p := mustDecode(t, d, exporterA, ipfix(8, set(3, tmpl), set(400, data)))
	if len(p.Records) != 0 || len(p.Options) != 1 {
		t.Fatalf("records = %d, options = %d; want 0, 1", len(p.Records), len(p.Options))
	}
	o := p.Options[0]
	if o.TemplateID != 400 || len(o.Scopes) != 1 || len(o.Options) != 2 ||
		o.Scopes[0].ID != 302 || uint(o.Scopes[0]) != 1 ||
		o.Options[0].ID != 305 || uint(o.Options[0]) != 1000 {
		t.Errorf("options record = %+v", o)
	}
	// GoFlow2 clears the enterprise bit for data templates but not for
	// options templates; Decode clears it for both.
	if e := o.Options[1]; e.Enterprise != docPEN || e.ID != 5 || uint(e) != 7 {
		t.Errorf("enterprise option = %+v; want enterprise %d, ID 5 (bit cleared), value 7", e, docPEN)
	}
}

func TestSFlow(t *testing.T) {
	d := NewDecoder(NewTemplates())
	hdr := ethernet(etherTypeIPv4, []uint16{100},
		ipv4Header(6, 0x28, ip4("198.51.100.7"), ip4("203.0.113.9"), 0, tcpHeader(51515, 443, 0x18)))
	compact := sflowFlowSample(512, 10, 20,
		sflowRawHeader(sflowHeaderEthernet, 1518, hdr),
		sflowExtSwitch(100, 200),
		sflowExtGateway(ip4("203.0.113.254"), 64496, 0, 64497, 64497, 64511),
	)
	hdr6 := ipv6Header(17, 0xb8, ip6("2001:db8::1"), ip6("2001:db8::2"), udpHeader(5353, 53))
	// Output format 1: the packet was discarded, and the value is a reason
	// code, not an ifIndex.
	expanded := sflowExpandedFlowSample(1024, 0, 11, 1, 0x102,
		sflowRawHeader(sflowHeaderIPv6, 82, hdr6))
	p := mustDecode(t, d, exporterA, sflowDatagram(ip4("192.0.2.9"), 3, compact, sflowCounterSample(), expanded))

	if p.Protocol != ProtocolSFlowV5 || p.ObservationDomain != 3 || p.Sequence != 77 ||
		p.SysUptimeMs != 654_321 || p.Agent != netip.MustParseAddr("192.0.2.9") || p.SamplesSkipped != 1 {
		t.Errorf("header = %+v", p)
	}
	if len(p.Records) != 2 {
		t.Fatalf("got %d records, want 2", len(p.Records))
	}

	r := p.Records[0]
	if r.Flags != 0 {
		t.Errorf("flags = %b", r.Flags)
	}
	wantBytes(t, r, IESourceMacAddress, []byte{0x02, 0, 0, 0, 0, 0x01})
	wantBytes(t, r, IEDestinationMacAddress, []byte{0x02, 0, 0, 0, 0, 0x02})
	wantBytes(t, r, IESourceIPv4Address, ip4("198.51.100.7"))
	wantBytes(t, r, IEDestinationIPv4Address, ip4("203.0.113.9"))
	wantBytes(t, r, IEBGPNextHopIPv4Address, ip4("203.0.113.254"))
	wantUints(t, r, map[uint16]uint64{
		IESamplingInterval: 512, IEPacketDeltaCount: 1, IEOctetDeltaCount: 1518,
		IEIngressInterface: 10, IEEgressInterface: 20,
		IEDot1qVlanID: 100, IEVlanID: 100, IEPostVlanID: 200,
		IEEthernetType: etherTypeIPv4, IEProtocolIdentifier: 6, IEIPClassOfService: 0x28,
		IESourceTransportPort: 51515, IEDestinationTransportPort: 443, IETCPControlBits: 0x18,
		IEBGPSourceASNumber:      64496, // SrcAS 0 falls back to the router's AS
		IEBGPDestinationASNumber: 64511,
	})

	r = p.Records[1]
	wantBytes(t, r, IESourceIPv6Address, ip6("2001:db8::1"))
	wantBytes(t, r, IEDestinationIPv6Address, ip6("2001:db8::2"))
	wantUints(t, r, map[uint16]uint64{
		IESamplingInterval: 1024, IEIngressInterface: 11, IEOctetDeltaCount: 82,
		IEEthernetType: etherTypeIPv6, IEProtocolIdentifier: 17, IEIPClassOfService: 0xb8,
		IESourceTransportPort: 5353, IEDestinationTransportPort: 53,
	})
	wantAbsent(t, r, IEEgressInterface, IESourceMacAddress, IETCPControlBits)
}

// TestSFlowDirection: a sample taken by the interface the packet left by is
// an egress one; every other says nothing, which reads as ingress.
func TestSFlowDirection(t *testing.T) {
	d := NewDecoder(NewTemplates())
	hdr := sflowRawHeader(sflowHeaderEthernet, 64, ethernet(etherTypeIPv4, nil,
		ipv4Header(17, 0, ip4("198.51.100.7"), ip4("203.0.113.9"), 0, udpHeader(1, 2))))
	p := mustDecode(t, d, exporterA, sflowDatagram(ip4("192.0.2.9"), 0,
		sflowFlowSampleFrom(20, 1, 10, 20, hdr),
		sflowFlowSampleFrom(10, 1, 10, 20, hdr),
		sflowFlowSampleFrom(10, 1, 10, 10, hdr),
		sflowFlowSampleFrom(1<<24|20, 1, 10, 20, hdr), // a VLAN, not an ifIndex
	))
	if len(p.Records) != 4 {
		t.Fatalf("%d records, want 4", len(p.Records))
	}
	wantUints(t, p.Records[0], map[uint16]uint64{IEFlowDirection: 1})
	for _, r := range p.Records[1:] {
		wantAbsent(t, r, IEFlowDirection)
	}
}

func TestSFlowHeaderFlags(t *testing.T) {
	d := NewDecoder(NewTemplates())
	full := ethernet(etherTypeIPv4, nil,
		ipv4Header(6, 0, ip4("198.51.100.7"), ip4("203.0.113.9"), 0, tcpHeader(1, 2, 0)))
	truncated := full[:14+20+2] // ends inside the TCP header
	arp := ethernet(0x0806, nil, make([]byte, 28))

	p := mustDecode(t, d, exporterA, sflowDatagram(ip4("192.0.2.9"), 0,
		sflowFlowSample(1, 1, 2, sflowRawHeader(sflowHeaderEthernet, 64, truncated)),
		sflowFlowSample(1, 1, 2, sflowRawHeader(sflowHeaderEthernet, 64, arp)),
	))
	if len(p.Records) != 2 {
		t.Fatalf("got %d records", len(p.Records))
	}
	if r := p.Records[0]; r.Flags != FlagHeaderTruncated {
		t.Errorf("truncated header: flags = %b, want FlagHeaderTruncated", r.Flags)
	} else {
		// What was reached before the end is still there.
		wantBytes(t, r, IESourceIPv4Address, ip4("198.51.100.7"))
		wantAbsent(t, r, IESourceTransportPort)
	}
	if r := p.Records[1]; r.Flags != FlagHeaderUnparsed {
		t.Errorf("ARP header: flags = %b, want FlagHeaderUnparsed", r.Flags)
	} else {
		wantUints(t, r, map[uint16]uint64{IEEthernetType: 0x0806})
		wantAbsent(t, r, IESourceIPv4Address, IESourceIPv6Address)
	}
}

func TestErrors(t *testing.T) {
	d := NewDecoder(NewTemplates())
	for _, tc := range []struct {
		name string
		data []byte
		want Protocol
	}{
		{"empty", nil, ProtocolUnknown},
		{"unknown version", []byte{0, 7, 0, 0}, ProtocolUnknown},
		{"truncated v5 header", []byte{0, 5, 0, 1, 0, 0}, ProtocolNetFlowV5},
		{"truncated v9 header", []byte{0, 9, 0, 1}, ProtocolNetFlowV9},
		{"truncated IPFIX header", []byte{0, 10, 0, 20}, ProtocolIPFIX},
		{"sFlow agent type 3", wbuf{}.u32(5).u32(3).u32(0), ProtocolSFlowV5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, err := d.Decode(exporterA, tc.data)
			var de *Error
			if !errors.As(err, &de) || de.Protocol != tc.want {
				t.Fatalf("Decode = %v, %v; want an *Error for %s", p, err, tc.want)
			}
			if p != nil {
				t.Errorf("an error came with a packet: %+v", p)
			}
			if tc.want == ProtocolUnknown && !errors.Is(err, ErrUnknownVersion) {
				t.Errorf("err = %v, want ErrUnknownVersion", err)
			}
		})
	}
}

func TestExpire(t *testing.T) {
	store := NewTemplates()
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	store.now = func() time.Time { return now }
	d := NewDecoder(store)
	mustDecode(t, d, exporterA, netflowV9(5, set(0, v9Template)))
	now = now.Add(10 * time.Minute)
	mustDecode(t, d, exporterB, ipfix(8, set(2, v9Template)))

	gone := store.Expire(now.Add(-5 * time.Minute))
	if len(gone) != 1 || gone[0].Exporter != exporterA || gone[0].Protocol != ProtocolNetFlowV9 ||
		gone[0].Domain != 5 || gone[0].TemplateID != 256 {
		t.Fatalf("Expire removed %+v; want exporter A's v9 template 256 only", gone)
	}
	if store.Len() != 1 {
		t.Errorf("Len = %d after expiry, want 1", store.Len())
	}
	if p := mustDecode(t, d, exporterA, netflowV9(5, set(256, v9Data(1)))); p.TemplatesMissing != 1 {
		t.Errorf("data for an expired template: templates missing = %d, want 1", p.TemplatesMissing)
	}
}
