package decode

// IANA IPFIX information element IDs that this package emits itself for
// NetFlow v5 records and sFlow samples. NetFlow v9 and IPFIX records carry
// whatever elements their templates name, mostly from the same registry
// (https://www.iana.org/assignments/ipfix/ipfix.xhtml).
const (
	IEOctetDeltaCount             uint16 = 1
	IEPacketDeltaCount            uint16 = 2
	IEProtocolIdentifier          uint16 = 4
	IEIPClassOfService            uint16 = 5
	IETCPControlBits              uint16 = 6
	IESourceTransportPort         uint16 = 7
	IESourceIPv4Address           uint16 = 8
	IESourceIPv4PrefixLength      uint16 = 9
	IEIngressInterface            uint16 = 10
	IEDestinationTransportPort    uint16 = 11
	IEDestinationIPv4Address      uint16 = 12
	IEDestinationIPv4PrefixLength uint16 = 13
	IEEgressInterface             uint16 = 14
	IEIPNextHopIPv4Address        uint16 = 15
	IEBGPSourceASNumber           uint16 = 16
	IEBGPDestinationASNumber      uint16 = 17
	IEBGPNextHopIPv4Address       uint16 = 18
	IEFlowEndSysUpTime            uint16 = 21
	IEFlowStartSysUpTime          uint16 = 22
	IESourceIPv6Address           uint16 = 27
	IEDestinationIPv6Address      uint16 = 28
	IESourceIPv6PrefixLength      uint16 = 29
	IEDestinationIPv6PrefixLength uint16 = 30
	IEICMPTypeCodeIPv4            uint16 = 32
	IESamplingInterval            uint16 = 34
	IESourceMacAddress            uint16 = 56
	IEVlanID                      uint16 = 58
	IEPostVlanID                  uint16 = 59
	IEFlowDirection               uint16 = 61
	IEIPNextHopIPv6Address        uint16 = 62
	IEBGPNextHopIPv6Address       uint16 = 63
	IEDestinationMacAddress       uint16 = 80
	IEICMPTypeCodeIPv6            uint16 = 139
	IEDot1qVlanID                 uint16 = 243
	IEEthernetType                uint16 = 256
)
