# Quirks

Behaviour of exporters and of the decoders under `decode/` that a reader of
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

### Uptime-relative times wrap every 49.7 days

NetFlow v5 and v9 give flow times as milliseconds since the exporter
booted, in a 32-bit counter that wraps after 49.7 days. `mapping`
subtracts in 32 bits, so a flow that straddles the wrap still gets the
right time. Tested in `TestMap` ("uptimes across the 32-bit wrap").

### Where a sampling rate comes from

A record's rate is resolved first match wins: the exporter's configured
rate, a rate in the record itself (sFlow always has one), a rate learned
from options records for the sampler or selector ID the record names, then
one learned for the exporter and observation domain as a whole. With none,
counts are left unscaled and the record is flagged `sampling_unknown`.
Tested by `TestSamplingPrecedence`.
