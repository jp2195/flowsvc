package decode

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"net/netip"

	"github.com/netsampler/goflow2/v2/decoders/netflow"
	"github.com/netsampler/goflow2/v2/decoders/netflowlegacy"
	"github.com/netsampler/goflow2/v2/decoders/sflow"
)

// ErrUnknownVersion is returned for a datagram that is none of NetFlow v5,
// NetFlow v9, IPFIX or sFlow v5.
var ErrUnknownVersion = errors.New("decode: unknown export protocol version")

// ErrDecoderPanic wraps a panic recovered from GoFlow2. One malformed
// datagram must cost that datagram, never the process.
var ErrDecoderPanic = errors.New("decode: decoder panicked")

// ErrTooManyRecords is returned for a datagram of more than MaxRecords
// records.
var ErrTooManyRecords = errors.New("decode: too many records in one datagram")

// MaxRecords is the most flow records one datagram may hold. A template may
// describe a one-byte record, and a 64 KiB datagram of those would become
// 65,000 stored rows; real records take tens of bytes, so even the largest
// datagram of them stays under this.
const MaxRecords = 4096

// Error is a datagram that could not be decoded. Protocol says which decoder
// rejected it (ProtocolUnknown with ErrUnknownVersion when none would take
// it), and is the label the collector counts decode errors by.
type Error struct {
	Protocol Protocol
	Err      error
}

func (e *Error) Error() string { return fmt.Sprintf("decode %s: %v", e.Protocol, e.Err) }
func (e *Error) Unwrap() error { return e.Err }

// Decoder decodes datagrams for one goroutine. See the package doc for what
// it shares and what it reuses.
type Decoder struct {
	view exporterTemplates
	buf  bytes.Buffer

	v5    netflowlegacy.PacketNetFlowV5
	v9    netflow.NFv9Packet
	ipfix netflow.IPFIXPacket
	sf    sflow.Packet

	pkt     Packet
	fields  []Field // backing store for every Record's and OptionsRecord's fields
	scratch []byte  // backing store for the values this package encodes itself
	hdr     header
}

// NewDecoder returns a Decoder that reads and writes templates in t.
func NewDecoder(t *Templates) *Decoder {
	return &Decoder{view: exporterTemplates{store: t}}
}

// Detect names the protocol a datagram's version field claims, without
// decoding it: sFlow v5 begins with the 32-bit version 5, NetFlow and IPFIX
// with a 16-bit one.
func Detect(data []byte) Protocol {
	switch {
	case len(data) >= 4 && binary.BigEndian.Uint32(data) == 5:
		return ProtocolSFlowV5
	case len(data) >= 2 && binary.BigEndian.Uint16(data) == 5:
		return ProtocolNetFlowV5
	case len(data) >= 2 && binary.BigEndian.Uint16(data) == 9:
		return ProtocolNetFlowV9
	case len(data) >= 2 && binary.BigEndian.Uint16(data) == 10:
		return ProtocolIPFIX
	}
	return ProtocolUnknown
}

// Decode decodes one datagram received from exporter. The result is valid
// until the next call (see the package doc).
//
// A data set whose template has not arrived is skipped and counted in
// Packet.TemplatesMissing; that is not an error. An error means the datagram
// as a whole was rejected, and returns no records.
func (d *Decoder) Decode(exporter netip.Addr, data []byte) (p *Packet, err error) {
	d.pkt = Packet{Records: d.pkt.Records[:0], Options: d.pkt.Options[:0]}
	d.fields = d.fields[:0]
	d.scratch = d.scratch[:0]
	d.view.rejected = 0

	proto := ProtocolUnknown
	defer func() {
		if r := recover(); r != nil {
			p, err = d.fail(proto, fmt.Errorf("%w: %v", ErrDecoderPanic, r))
		}
	}()

	// GoFlow2 reads from a *bytes.Buffer. Copying the datagram into one the
	// Decoder owns costs a memmove and no allocation once it has grown, and
	// means the values Decode returns never alias the caller's read buffer.
	d.buf.Reset()
	d.buf.Write(data)

	switch proto = Detect(data); proto {
	case ProtocolSFlowV5:
		if err := checkSFlow(data); err != nil {
			return d.fail(proto, err)
		}
		return d.decodeSFlow()
	case ProtocolNetFlowV5:
		return d.decodeNetFlowV5()
	case ProtocolNetFlowV9:
		d.view.exporter = exporter
		return d.decodeNetFlow(9)
	case ProtocolIPFIX:
		d.view.exporter = exporter
		return d.decodeNetFlow(10)
	}
	return nil, &Error{Protocol: ProtocolUnknown, Err: ErrUnknownVersion}
}

func (d *Decoder) fail(p Protocol, err error) (*Packet, error) {
	d.pkt.Records = d.pkt.Records[:0]
	d.pkt.Options = d.pkt.Options[:0]
	return nil, &Error{Protocol: p, Err: err}
}

// NetFlow v9 and IPFIX.

func (d *Decoder) decodeNetFlow(version uint16) (*Packet, error) {
	proto := ProtocolNetFlowV9
	if version == 10 {
		proto = ProtocolIPFIX
	}
	d.v9 = netflow.NFv9Packet{}
	d.ipfix = netflow.IPFIXPacket{}
	err := netflow.DecodeMessageVersion(&d.buf, &d.view, &d.v9, &d.ipfix)
	// A missing template is joined into the error but does not stop the
	// decoder: every other set in the datagram is still decoded, and the
	// skipped one comes back as a RawFlowSet. Any other error stops it.
	if err != nil && !errors.Is(err, netflow.ErrorTemplateNotFound) {
		return d.fail(proto, err)
	}
	d.pkt.Protocol = proto
	d.pkt.TemplatesRejected = d.view.rejected
	var sets []any
	if version == 9 {
		d.pkt.ObservationDomain = d.v9.SourceId
		d.pkt.Sequence = d.v9.SequenceNumber
		d.pkt.ExportSecs = d.v9.UnixSeconds
		d.pkt.SysUptimeMs = d.v9.SystemUptime
		sets = d.v9.FlowSets
	} else {
		d.pkt.ObservationDomain = d.ipfix.ObservationDomainId
		d.pkt.Sequence = d.ipfix.SequenceNumber
		d.pkt.ExportSecs = d.ipfix.ExportTime
		sets = d.ipfix.FlowSets
	}
	for _, s := range sets {
		switch s := s.(type) {
		case netflow.DataFlowSet:
			if len(d.pkt.Records)+len(s.Records) > MaxRecords {
				return d.fail(proto, ErrTooManyRecords)
			}
			for i := range s.Records {
				d.pkt.Records = append(d.pkt.Records, Record{Fields: d.appendDataFields(s.Records[i].Values)})
			}
		case netflow.OptionsDataFlowSet:
			for i := range s.Records {
				d.pkt.Options = append(d.pkt.Options, OptionsRecord{
					TemplateID: s.Id,
					Scopes:     d.appendDataFields(s.Records[i].ScopesValues),
					Options:    d.appendDataFields(s.Records[i].OptionsValues),
				})
			}
		case netflow.RawFlowSet:
			d.pkt.TemplatesMissing++
		}
	}
	return &d.pkt, nil
}

// appendDataFields copies GoFlow2's fields into the field store and returns
// them as one capped slice, so a caller appending to it cannot overwrite the
// next record's fields.
func (d *Decoder) appendDataFields(values []netflow.DataField) []Field {
	start := len(d.fields)
	for i := range values {
		v := &values[i]
		b, _ := v.Value.([]byte)
		f := Field{ID: v.Type, Value: b}
		if v.PenProvided {
			f.Enterprise = v.Pen
			// GoFlow2 clears the enterprise bit in data templates but
			// leaves it set in options templates.
			f.ID &^= 0x8000
		}
		d.fields = append(d.fields, f)
	}
	return d.fields[start:len(d.fields):len(d.fields)]
}

// NetFlow v5.

func (d *Decoder) decodeNetFlowV5() (*Packet, error) {
	d.v5 = netflowlegacy.PacketNetFlowV5{Records: d.v5.Records[:0]}
	if err := netflowlegacy.DecodeMessageVersion(&d.buf, &d.v5); err != nil {
		return d.fail(ProtocolNetFlowV5, err)
	}
	p := &d.pkt
	p.Protocol = ProtocolNetFlowV5
	p.Sequence = d.v5.FlowSequence
	p.ExportSecs = d.v5.UnixSecs
	p.ExportNsecs = d.v5.UnixNSecs
	p.SysUptimeMs = d.v5.SysUptime
	// The top two bits are the sampling mode; the interval is the rest.
	interval := uint32(d.v5.SamplingInterval & 0x3fff)
	for i := range d.v5.Records {
		r := &d.v5.Records[i]
		start := len(d.fields)
		d.u32(IESourceIPv4Address, uint32(r.SrcAddr))
		d.u32(IEDestinationIPv4Address, uint32(r.DstAddr))
		d.u32(IEIPNextHopIPv4Address, uint32(r.NextHop))
		d.u16(IEIngressInterface, r.Input)
		d.u16(IEEgressInterface, r.Output)
		d.u32(IEPacketDeltaCount, r.DPkts)
		d.u32(IEOctetDeltaCount, r.DOctets)
		d.u32(IEFlowStartSysUpTime, r.First)
		d.u32(IEFlowEndSysUpTime, r.Last)
		d.u16(IESourceTransportPort, r.SrcPort)
		d.u16(IEDestinationTransportPort, r.DstPort)
		d.u8(IETCPControlBits, r.TCPFlags)
		d.u8(IEProtocolIdentifier, r.Proto)
		d.u8(IEIPClassOfService, r.Tos)
		d.u16(IEBGPSourceASNumber, r.SrcAS)
		d.u16(IEBGPDestinationASNumber, r.DstAS)
		d.u8(IESourceIPv4PrefixLength, r.SrcMask)
		d.u8(IEDestinationIPv4PrefixLength, r.DstMask)
		if interval != 0 {
			d.u32(IESamplingInterval, interval)
		}
		p.Records = append(p.Records, Record{Fields: d.fields[start:len(d.fields):len(d.fields)]})
	}
	return p, nil
}

// sFlow v5.

// maxSFlowRecords is the most flow records one sFlow sample may claim, the
// same limit GoFlow2 applies to every sample type except expanded flow
// samples.
const maxSFlowRecords = 1000

// checkSFlow walks the datagram's sample headers the way GoFlow2 will, and
// rejects an expanded flow sample (format 3) claiming more flow records than
// maxSFlowRecords or than its own length could hold. GoFlow2 v2.2.7 sizes
// that sample's record slice from the claimed count without a bound, so a
// single datagram claiming 2^32-1 records would ask for about 100 GB.
// GoFlow2's main branch caps it since v2.2.7; this check can go once a
// release includes that.
func checkSFlow(b []byte) error {
	// version, agent address type, agent address, sub-agent ID, sequence,
	// uptime, sample count.
	if len(b) < 8 {
		return nil // too short for GoFlow2 too; it reports the error
	}
	off := 8
	switch binary.BigEndian.Uint32(b[4:8]) {
	case 1:
		off += 4
	case 2:
		off += 16
	default:
		return nil
	}
	off += 12
	if len(b) < off+4 {
		return nil
	}
	n := binary.BigEndian.Uint32(b[off:])
	off += 4
	for i := uint32(0); i < n && len(b)-off >= 8; i++ {
		format := binary.BigEndian.Uint32(b[off:])
		length := int(binary.BigEndian.Uint32(b[off+4:]))
		off += 8
		if length > len(b)-off {
			return nil // GoFlow2 stops at a sample that overruns the datagram
		}
		body := b[off : off+length]
		off += length
		// Expanded flow sample: sequence, source type, source index, rate,
		// pool, drops, input format, input, output format, output, then the
		// record count at byte 40. Each record is at least an 8-byte header.
		if format == 3 && len(body) >= 44 {
			count := binary.BigEndian.Uint32(body[40:44])
			if count > maxSFlowRecords || int(count) > (len(body)-44)/8 {
				return fmt.Errorf("expanded flow sample %d claims %d flow records in %d bytes", i, count, len(body))
			}
		}
	}
	return nil
}

// sFlow interface format, the top two bits of a compact sample's input and
// output: 0 is an ifIndex, 1 a discard reason, 2 a count of interfaces.
const sflowIfIndex = 0

func (d *Decoder) decodeSFlow() (*Packet, error) {
	d.sf = sflow.Packet{}
	if err := sflow.DecodeMessageVersion(&d.buf, &d.sf); err != nil {
		return d.fail(ProtocolSFlowV5, err)
	}
	p := &d.pkt
	p.Protocol = ProtocolSFlowV5
	p.ObservationDomain = d.sf.SubAgentId
	p.Sequence = d.sf.SequenceNumber
	p.SysUptimeMs = d.sf.Uptime
	if a, ok := netip.AddrFromSlice(d.sf.AgentIP); ok {
		p.Agent = a
	}
	for _, s := range d.sf.Samples {
		switch s := s.(type) {
		case sflow.FlowSample:
			d.sflowSample(&s.Header, s.SamplingRate,
				s.Input>>30, s.Input&0x3fffffff,
				s.Output>>30, s.Output&0x3fffffff,
				s.Records)
		case sflow.ExpandedFlowSample:
			d.sflowSample(&s.Header, s.SamplingRate,
				s.InputIfFormat, s.InputIfValue,
				s.OutputIfFormat, s.OutputIfValue,
				s.Records)
		case nil:
			// The datagram claimed more samples than it held.
		default:
			p.SamplesSkipped++
		}
	}
	return p, nil
}

func (d *Decoder) sflowSample(h *sflow.SampleHeader, rate, inFmt, in, outFmt, out uint32, records []sflow.FlowRecord) {
	start := len(d.fields)
	var flags Flag
	d.u32(IESamplingInterval, rate)
	d.u32(IEPacketDeltaCount, 1)
	if inFmt == sflowIfIndex {
		d.u32(IEIngressInterface, in)
	}
	if outFmt == sflowIfIndex {
		d.u32(IEEgressInterface, out)
		// The source ID names the interface that sampled the packet (type
		// 0, an ifIndex). When that is the output, the packet was sampled
		// leaving, and an agent that samples it entering too reports it
		// twice.
		if h.SourceIdType == 0 && h.SourceIdValue == out && (inFmt != sflowIfIndex || in != out) {
			d.u8(IEFlowDirection, 1)
		}
	}
	for i := range records {
		switch r := records[i].Data.(type) {
		case sflow.SampledHeader:
			d.u32(IEOctetDeltaCount, r.FrameLength)
			parseHeader(r.Protocol, r.HeaderData, &d.hdr)
			d.appendHeader(&d.hdr)
			flags |= d.hdr.flags
		case sflow.SampledIPv4:
			d.u32(IEOctetDeltaCount, r.Length)
			d.u16(IEEthernetType, etherTypeIPv4)
			d.field(IESourceIPv4Address, r.SrcIP)
			d.field(IEDestinationIPv4Address, r.DstIP)
			d.sampledIP(&r.SampledIPBase, r.Tos)
		case sflow.SampledIPv6:
			d.u32(IEOctetDeltaCount, r.Length)
			d.u16(IEEthernetType, etherTypeIPv6)
			d.field(IESourceIPv6Address, r.SrcIP)
			d.field(IEDestinationIPv6Address, r.DstIP)
			d.sampledIP(&r.SampledIPBase, r.Priority)
		case sflow.SampledEthernet:
			d.field(IESourceMacAddress, r.SrcMac)
			d.field(IEDestinationMacAddress, r.DstMac)
			d.u16(IEEthernetType, uint16(r.EthType))
		case sflow.ExtendedSwitch:
			d.u16(IEVlanID, uint16(r.SrcVlan))
			d.u16(IEPostVlanID, uint16(r.DstVlan))
		case sflow.ExtendedRouter:
			d.nextHop(IEIPNextHopIPv4Address, IEIPNextHopIPv6Address, r.NextHop)
		case sflow.ExtendedGateway:
			d.nextHop(IEBGPNextHopIPv4Address, IEBGPNextHopIPv6Address, r.NextHop)
			// Same rules as GoFlow2's own producer: the destination is the
			// last AS of the path, or the router's own AS when the path is
			// empty (the destination is local); the source falls back to
			// the router's AS too.
			dst := r.AS
			if n := len(r.ASPath); n > 0 {
				dst = r.ASPath[n-1]
			}
			src := r.SrcAS
			if src == 0 {
				src = r.AS
			}
			d.u32(IEBGPSourceASNumber, src)
			d.u32(IEBGPDestinationASNumber, dst)
		}
	}
	d.pkt.Records = append(d.pkt.Records, Record{Fields: d.fields[start:len(d.fields):len(d.fields)], Flags: flags})
}

func (d *Decoder) sampledIP(r *sflow.SampledIPBase, tos uint32) {
	d.u8(IEProtocolIdentifier, uint8(r.Protocol))
	d.u8(IEIPClassOfService, uint8(tos))
	switch r.Protocol {
	case 1, 58:
		// sFlow's IP records put ICMP type and code in the port fields.
		id := IEICMPTypeCodeIPv4
		if r.Protocol == 58 {
			id = IEICMPTypeCodeIPv6
		}
		d.u16(id, uint16(r.SrcPort)<<8|uint16(r.DstPort&0xff))
	default:
		d.u16(IESourceTransportPort, uint16(r.SrcPort))
		d.u16(IEDestinationTransportPort, uint16(r.DstPort))
		if r.Protocol == 6 {
			d.u8(IETCPControlBits, uint8(r.TcpFlags))
		}
	}
}

func (d *Decoder) nextHop(v4, v6 uint16, addr []byte) {
	switch len(addr) {
	case 4:
		d.field(v4, addr)
	case 16:
		d.field(v6, addr)
	}
}

// appendHeader emits what parseHeader found.
func (d *Decoder) appendHeader(h *header) {
	if h.hasMAC {
		d.bytes(IESourceMacAddress, h.srcMAC[:])
		d.bytes(IEDestinationMacAddress, h.dstMAC[:])
	}
	if h.hasVLAN {
		d.u16(IEDot1qVlanID, h.vlan)
	}
	if h.etherType != 0 {
		d.u16(IEEthernetType, h.etherType)
	}
	switch h.ipVersion {
	case 4:
		d.field(IESourceIPv4Address, h.src)
		d.field(IEDestinationIPv4Address, h.dst)
	case 6:
		d.field(IESourceIPv6Address, h.src)
		d.field(IEDestinationIPv6Address, h.dst)
	default:
		return
	}
	d.u8(IEProtocolIdentifier, h.proto)
	d.u8(IEIPClassOfService, h.tos)
	if h.hasPorts {
		d.u16(IESourceTransportPort, h.srcPort)
		d.u16(IEDestinationTransportPort, h.dstPort)
	}
	if h.hasTCPFlags {
		d.u8(IETCPControlBits, h.tcpFlags)
	}
	if h.hasICMP {
		id := IEICMPTypeCodeIPv4
		if h.ipVersion == 6 {
			id = IEICMPTypeCodeIPv6
		}
		d.u16(id, uint16(h.icmpType)<<8|uint16(h.icmpCode))
	}
}

// Field emitters. field keeps a value that already lives in decoder-owned
// memory; the others write theirs into scratch first.

func (d *Decoder) field(id uint16, v []byte) {
	d.fields = append(d.fields, Field{ID: id, Value: v})
}

func (d *Decoder) bytes(id uint16, v []byte) {
	start := len(d.scratch)
	d.scratch = append(d.scratch, v...)
	d.field(id, d.scratch[start:len(d.scratch):len(d.scratch)])
}

func (d *Decoder) u8(id uint16, v uint8) {
	d.bytes(id, []byte{v})
}

func (d *Decoder) u16(id uint16, v uint16) {
	start := len(d.scratch)
	d.scratch = binary.BigEndian.AppendUint16(d.scratch, v)
	d.field(id, d.scratch[start:len(d.scratch):len(d.scratch)])
}

func (d *Decoder) u32(id uint16, v uint32) {
	start := len(d.scratch)
	d.scratch = binary.BigEndian.AppendUint32(d.scratch, v)
	d.field(id, d.scratch[start:len(d.scratch):len(d.scratch)])
}
