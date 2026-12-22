# Quirks

Behavior of exporters and of the decoders under `decode/` that a reader of
the code would not predict. Each entry says what happens, what this
service does about it, and where that is tested.

## GoFlow2 v2.2.7

### The IPFIX enterprise bit is cleared in data templates, not options templates

GoFlow2 clears the enterprise bit (0x8000) of an element ID when it decodes
an IPFIX data template, but keeps it set when it decodes an options
template. `decode` clears it in both cases, so an enterprise-specific
element has the same ID wherever it appears.
Tested by `TestIPFIXOptions`.

### An sFlow sample in a vendor format rejects the whole datagram

sFlow sample formats carry an enterprise number in their top 20 bits.
GoFlow2 accepts only the standard formats (enterprise 0) and returns an
error for any other, which fails the whole datagram rather than skipping
that sample. Such a datagram is counted as an sFlow decode error.

### An sFlow expanded flow sample's record count is not bounded

GoFlow2 caps the record count it will allocate for at 1000 for every sFlow
sample type except expanded flow samples (format 3), where it sizes the
slice from whatever count the datagram claims. One datagram claiming
2^32-1 records asks for about 100 GB. `decode` walks the sample headers
first and rejects the datagram if an expanded flow sample claims more than
1000 records or more than its own length could hold.
Tested by `TestSFlowExpandedRecordCountIsBounded`.

GoFlow2's main branch applies the same 1000-record cap to expanded flow
samples since v2.2.7. Once a release includes it, `checkSFlow` can go.

### Only the first AS-path segment of an sFlow extended gateway record is read

The extended gateway record can carry several AS-path segments. GoFlow2
reads the first and stops, so a record with more than one segment either
fails to decode or yields a destination AS taken from the first segment.
`decode` takes the destination AS from the last AS of what GoFlow2
returns, as GoFlow2's own producer does.

### A data set whose template is missing does not fail the datagram

NetFlow v9 and IPFIX data sets that arrive before their template come back
from GoFlow2 as raw sets, with the error joined into the result rather
than returned on its own. `decode` counts them in
`Packet.TemplatesMissing`, keeps every other set in the datagram, and does
not report an error. Tested by `TestTemplateMissingThenArrives`.

## sFlow

### Interface values are only ifIndexes when their format bits say so

The input and output of a compact flow sample pack a 2-bit format above a
30-bit value: format 0 is an ifIndex, 1 a discard reason, 2 a count of
interfaces. GoFlow2 hands the raw 32-bit value through. `decode` emits an
interface element only for format 0, so a discard reason is never reported
as an ifIndex. Tested by `TestSFlow`.

### A sample's direction is in its source ID

sFlow has no direction field, but every flow sample names the interface
that took it. When that is the packet's output interface, `decode` gives the
flow direction 1 (egress), so an agent that samples packets both entering
and leaving is not counted twice. Tested by `TestSFlowDirection`.

## NetFlow and IPFIX conventions the mapper relies on

### ICMP type and code in the destination port

NetFlow v5 has no ICMP fields, and many NetFlow v9 exporters send none:
by long convention the destination port carries `type << 8 | code` for
ICMP and ICMPv6 flows. `mapping` reads the ICMP elements when a record has
them and falls back to the destination port otherwise, which it then
clears, so an ICMP flow never shows a port.
Tested in `TestMap` ("ICMP in the destination port").

### Absent next hops are exported as zeros

Exporters fill a next hop they do not know with 0.0.0.0 or ::. `mapping`
treats an all-zero address as absent and leaves the field empty.

### Which element a byte count is read from

Exporters count bytes in different elements. `mapping` takes the first of
these a record has, and the packet element beside it: octetDeltaCount (1),
octetTotalCount (85), layer2OctetDeltaCount (352) and its total (353),
initiatorOctets (231), then the counts after the exporter's own changes,
postOctetDeltaCount (23) and its total (171), which are all an egress
NetFlow v9 record may have. A record with none is stored with 0 bytes and
flagged `no_byte_count`. Tested by `TestCounters`.

### A bidirectional record is stored as two flows

Firewalls export one record for both directions of a connection, counted in
initiatorOctets and responderOctets (231, 232), and RFC 5103 exporters
repeat an element under enterprise number 29305 for the reverse direction.
`mapping` stores the reverse as a flow of its own, ends exchanged, flagged
`biflow_reverse`. A connection with nothing sent back is one flow.
Tested by `TestMapReverse`.

### Uptime-relative times wrap every 49.7 days

NetFlow v5 and v9 give flow times as milliseconds since the exporter
booted, in a 32-bit counter that wraps after 49.7 days. `mapping`
subtracts in 32 bits, so a flow that straddles the wrap still gets the
right time. Tested in `TestMap` ("uptimes across the 32-bit wrap").

### Where a sampling rate comes from

A record's rate is resolved first match wins: the exporter's configured
rate, a rate in the record itself (sFlow always has one), a rate learned
from options records for the sampler or selector ID the record names (in
the record's own observation domain, then in any other domain of the same
exporter), then one learned for the exporter and observation domain as a
whole. With none, counts are left unscaled and the record is flagged
`sampling_unknown`. Tested by `TestSamplingPrecedence` and
`TestSamplingAcrossDomains`.

## Cisco

Learned from the captures in `testdata/pcap/cisco/`, taken from Cisco
virtual devices (`testdata/pcap/README.md` has the setup).
`TestCorpusFindings` pins each of these.

### IOS XE sends options records in a domain of their own

IOS XE 17.18 (Catalyst 8000v) exports its options records (sampler
table, interface table, exporter statistics) with observation domain
(NetFlow v9 source ID) 6, and its flow records with 256, in both NetFlow
v9 and IPFIX. A rate learned per domain never reaches the flows, so
`mapping` looks a named sampler up across the exporter's domains when the
record's own domain has no rate for it.

### IOS XE names a flow's sampler only when the record asks for it

A sampled IOS XE monitor exports its sampler table (sampler ID in 1 byte,
mode, `samplerRandomInterval`, and a NUL-padded name), but a flow record
carries the sampler ID (element 48) only if the flow record has
`collect flow sampler`. Without it nothing ties a flow to a rate: the
flows are flagged `sampling_unknown`. Configure the field, or set the
exporter's rate in `sampling_rates`.

An unsampled monitor exports no sampling information at all, so its flows
are flagged too; `sampling_rates: {<exporter>: 1}` says they are whole.

### IOS XE scopes its interface table to the exporter's address

The interface table's NetFlow v9 options scope is System (scope type 1),
whose 4-byte value is the exporter's own IPv4 address.

### Catalyst 9000v cannot be a capture source

Catalyst 9000v 17.18.2 refuses a monitor in the output direction whose
record matches `interface input`. With input monitors on two routed
ports and an exporter in the management VRF, its forwarding-plane process
faulted and the switch reloaded within minutes, before any flow left it.
There is no capture from it.

### Classic IOS NetFlow v5 never says it is sampled

IOS 15.9(3)M (IOSv) sends NetFlow v5 headers with sampling mode 0 and
interval 0 whether or not the interface is sampled: with random sampled
NetFlow (`flow-sampler-map`, 1 in 2) the header is the same as without.
Every v5 flow from classic IOS is flagged `sampling_unknown`; set the
exporter's rate in `sampling_rates`, 1 if it is unsampled.

### Classic IOS NetFlow v9 names its sampler

With `ip flow-export version 9` and `ip flow-export template options
sampler`, sampled flows carry the sampler ID (element 48) and an options
record gives its rate, so flows are scaled. Flows exported before the
first sampler table, up to a template options timeout after export
starts, are flagged. Classic IOS, and IOS Flexible NetFlow, send options
and flows in observation domain 0.

### IOS Flexible NetFlow behaves like IOS XE's

IOS 15.9(3)M Flexible NetFlow with `collect flow sampler` exports a
sampler table and flows that name it, in NetFlow v9 and IPFIX, for IPv4
and IPv6 records: every flow is scaled. An exporter sends its options
records on schedule even while no monitor uses it.

### IOS XR's virtual routers have no NetFlow

Neither XRd 26.1.1 nor IOS XRv 9000 26.1.1 accepts `flow exporter-map`
or `sampler-map`: `flow` is FlowSpec only, and the XRv 9000 image has no
NetFlow parser or process. There is no IOS XR capture.

### NX-OS 9000v has sFlow, not NetFlow

Nexus 9000v 10.6(2) refuses `feature netflow` ("not supported on the
platform") and offers `feature sflow`, with a sampling rate of at least 1
in 4096. Its sampler counts packets but never takes a flow sample: 20,000
pings to an interface and 20,000 through the switch moved its packet count
by 40,000 and 80,000 with no samples taken. Its capture holds counter
samples and decodes to no flows. The collector has to be reached through
`vrf management`.
