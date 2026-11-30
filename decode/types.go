package decode

import "net/netip"

// Protocol is the export protocol of a datagram.
type Protocol uint8

const (
	ProtocolUnknown Protocol = iota
	ProtocolNetFlowV5
	ProtocolNetFlowV9
	ProtocolIPFIX
	ProtocolSFlowV5
)

func (p Protocol) String() string {
	switch p {
	case ProtocolNetFlowV5:
		return "netflow_v5"
	case ProtocolNetFlowV9:
		return "netflow_v9"
	case ProtocolIPFIX:
		return "ipfix"
	case ProtocolSFlowV5:
		return "sflow_v5"
	}
	return "unknown"
}

// Field is one information element of a record.
//
// Value is the element's bytes as exported, in network byte order, and
// aliases memory the Decoder reuses (see the package doc). Its length is the
// exporter's choice: IPFIX allows reduced-size encoding, so a counter may be
// 4 bytes from one exporter and 8 from another.
type Field struct {
	// Enterprise is the IANA private enterprise number of an
	// enterprise-specific IPFIX element, 0 for an IANA-registered one and
	// for every NetFlow v9 field.
	Enterprise uint32
	// ID is the element ID, with the IPFIX enterprise bit cleared.
	ID    uint16
	Value []byte
}

// Flag marks something about a record that its fields cannot express.
type Flag uint32

const (
	// FlagHeaderTruncated: an sFlow sampled header ended before the parser
	// reached the transport ports. The fields it did reach are present.
	FlagHeaderTruncated Flag = 1 << iota
	// FlagHeaderUnparsed: an sFlow sampled header used a protocol or
	// EtherType the parser does not handle, so it yielded no addresses.
	FlagHeaderUnparsed
)

// Record is one flow: a NetFlow v5 record, a NetFlow v9 or IPFIX data
// record, or an sFlow flow sample.
type Record struct {
	Fields []Field
	Flags  Flag
}

// Lookup returns the first field with this enterprise number and element ID.
func (r *Record) Lookup(enterprise uint32, id uint16) (Field, bool) {
	for _, f := range r.Fields {
		if f.ID == id && f.Enterprise == enterprise {
			return f, true
		}
	}
	return Field{}, false
}

// OptionsRecord is a NetFlow v9 or IPFIX options data record: metadata such
// as a sampler's interval, scoped to the exporter, an interface or a sampler
// ID by Scopes.
type OptionsRecord struct {
	TemplateID uint16
	Scopes     []Field
	Options    []Field
}

// Packet is one decoded datagram.
type Packet struct {
	Protocol Protocol

	// NetFlow v9 source ID, IPFIX observation domain ID, sFlow sub-agent
	// ID. 0 for NetFlow v5.
	ObservationDomain uint32
	// The datagram's sequence number as exported: flows seen for NetFlow
	// v5, datagrams for NetFlow v9, data records for IPFIX, datagrams for
	// sFlow.
	Sequence uint32

	// The exporter's clock when it sent the datagram. ExportNsecs is set
	// only by NetFlow v5. Both are 0 for sFlow, which carries no wall clock.
	ExportSecs  uint32
	ExportNsecs uint32
	// Milliseconds since the exporter booted, the base NetFlow v5 and v9
	// record times (IEFlowStartSysUpTime, IEFlowEndSysUpTime) are relative
	// to. sFlow sets it too. 0 for IPFIX.
	SysUptimeMs uint32

	// sFlow's agent address, which can differ from the datagram's source.
	// Invalid for the other protocols.
	Agent netip.Addr

	Records []Record
	Options []OptionsRecord

	// TemplatesMissing counts data sets skipped because their template has
	// not arrived yet from this exporter and observation domain.
	TemplatesMissing int
	// TemplatesRejected counts templates in this datagram that were not
	// stored because they exceeded a TemplateLimits bound.
	TemplatesRejected int
	// SamplesSkipped counts sFlow counter and drop samples, which carry no
	// flows.
	SamplesSkipped int
}
