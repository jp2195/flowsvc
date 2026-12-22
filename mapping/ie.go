package mapping

import "github.com/jp2195/flowsvc/decode"

// IANA IPFIX information elements the mapper reads. The ones decode emits
// itself are decode's constants; the rest arrive only from NetFlow v9 and
// IPFIX templates.
const (
	ieOctetDeltaCount               = decode.IEOctetDeltaCount
	iePacketDeltaCount              = decode.IEPacketDeltaCount
	ieProtocolIdentifier            = decode.IEProtocolIdentifier
	ieIPClassOfService              = decode.IEIPClassOfService
	ieTCPControlBits                = decode.IETCPControlBits
	ieSrcPort                       = decode.IESourceTransportPort
	ieSrcIPv4                       = decode.IESourceIPv4Address
	ieIngressInterface              = decode.IEIngressInterface
	ieDstPort                       = decode.IEDestinationTransportPort
	ieDstIPv4                       = decode.IEDestinationIPv4Address
	ieEgressInterface               = decode.IEEgressInterface
	ieNextHopIPv4                   = decode.IEIPNextHopIPv4Address
	ieBGPSrcAS                      = decode.IEBGPSourceASNumber
	ieBGPDstAS                      = decode.IEBGPDestinationASNumber
	ieBGPNextHopIPv4                = decode.IEBGPNextHopIPv4Address
	ieFlowEndSysUpTime              = decode.IEFlowEndSysUpTime
	ieFlowStartSysUpTime            = decode.IEFlowStartSysUpTime
	ieSrcIPv6                       = decode.IESourceIPv6Address
	ieDstIPv6                       = decode.IEDestinationIPv6Address
	ieICMPTypeCodeIPv4              = decode.IEICMPTypeCodeIPv4
	ieSamplingInterval              = decode.IESamplingInterval
	ieVlanID                        = decode.IEVlanID
	iePostVlanID                    = decode.IEPostVlanID
	ieNextHopIPv6                   = decode.IEIPNextHopIPv6Address
	ieBGPNextHopIPv6                = decode.IEBGPNextHopIPv6Address
	ieICMPTypeCodeIPv6              = decode.IEICMPTypeCodeIPv6
	ieDot1qVlanID                   = decode.IEDot1qVlanID
	ieEthernetType                  = decode.IEEthernetType
	ieFlowDirection                 = decode.IEFlowDirection
	ieFlowSamplerID          uint16 = 48
	ieSamplerRandomInterval  uint16 = 50
	ieOctetTotalCount        uint16 = 85
	ieForwardingStatus       uint16 = 89
	iePacketTotalCount       uint16 = 86
	ieFlowStartSeconds       uint16 = 150
	ieFlowEndSeconds         uint16 = 151
	ieFlowStartMillis        uint16 = 152
	ieFlowEndMillis          uint16 = 153
	ieFlowStartMicros        uint16 = 154
	ieFlowEndMicros          uint16 = 155
	ieFlowStartNanos         uint16 = 156
	ieFlowEndNanos           uint16 = 157
	ieFlowStartDeltaMicros   uint16 = 158
	ieFlowEndDeltaMicros     uint16 = 159
	ieSystemInitTimeMillis   uint16 = 160
	iePostOctetDeltaCount    uint16 = 23
	iePostPacketDeltaCount   uint16 = 24
	iePostOctetTotalCount    uint16 = 171
	iePostPacketTotalCount   uint16 = 172
	ieInitiatorOctets        uint16 = 231
	ieResponderOctets        uint16 = 232
	ieInitiatorPackets       uint16 = 298
	ieResponderPackets       uint16 = 299
	ieLayer2OctetDeltaCount  uint16 = 352
	ieLayer2OctetTotalCount  uint16 = 353
	ieICMPTypeIPv4           uint16 = 176
	ieICMPCodeIPv4           uint16 = 177
	ieICMPTypeIPv6           uint16 = 178
	ieICMPCodeIPv6           uint16 = 179
	iePostDot1qVlanID        uint16 = 254
	ieSelectorID             uint16 = 302
	ieSamplingPacketInterval uint16 = 305
	ieSamplingPacketSpace    uint16 = 306
)

// penReverse is the enterprise number RFC 5103 gives the reverse direction
// of a bidirectional flow: element n of it is element n seen the other way.
const penReverse = 29305
