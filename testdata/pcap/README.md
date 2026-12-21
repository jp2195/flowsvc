# Capture corpus

Real exporters' datagrams, replayed through `decode` and `mapping` by
`go test ./internal/corpus`. Each `VENDOR/MODEL-OS-….pcap` has a
`.golden.json` beside it: what the capture decodes and maps to, flow by
flow. A change that alters what a real exporter's flows become shows up as
a diff of that file. The same datagrams seed the `decode` and `mapping`
fuzz targets.

Vendor behavior the captures showed is in [docs/quirks.md](../../docs/quirks.md).

## The captures

| File | Device | Export | Datagrams | Flows |
|---|---|---|---|---|
| `cisco/c8000v-iosxe-17.18.2-netflow-v9.pcap` | Catalyst 8000v, IOS XE 17.18.2 | NetFlow v9, unsampled, uptime-relative times, interface-table and exporter-stats options | 97 | 136 |
| `cisco/c8000v-iosxe-17.18.2-ipfix-sampled.pcap` | Catalyst 8000v, IOS XE 17.18.2 | IPFIX, random 1 in 2, absolute times, sampler-table, interface-table and exporter-stats options | 121 | 150 |
| `cisco/n9000v-nxos-10.6.2-sflow.pcap` | Nexus 9000v, NX-OS 10.6(2) | sFlow v5, 1 in 4096, counter samples only | 74 | 0 |
| `cisco/iosv-ios-15.9.3m12-netflow-v5-v9.pcap` | IOSv, IOS 15.9(3)M12 | NetFlow v5, then v5 under random 1 in 2, then NetFlow v9 under random 1 in 2 with sampler options | 38 | 248 |
| `cisco/iosv-ios-15.9.3m12-fnf-v9-ipfix-sampled.pcap` | IOSv, IOS 15.9(3)M12 | Flexible NetFlow, random 1 in 2, IPv4 and IPv6, NetFlow v9 then IPFIX, sampler-table and interface-table options | 98 | 78 |

Captured 2026-12-21 from virtual devices in a Cisco Modeling Labs
topology: about five and a half minutes each from the Catalyst 8000v and
Nexus 9000v, three and a half and eleven and a half from the IOSv routers,
whose windows span the moments their export was switched. The Catalyst
and Nexus traffic was the lab's own: routing protocols, management
polling, NTP, and pings and traceroutes between routers. The IOSv routers
pinged and traced each other's loopbacks, over IPv4 and IPv6, through an
IOS XRv 9000. They are real devices' encodings, not a customer network's
traffic mix.

The Catalyst 8000v flow records matched IPv4 ToS, protocol, addresses,
ports, input interface and direction, and collected source and
destination AS, next hop, masks, minimum TTL, output interface, TCP
flags, 64-bit byte and packet counters and first and last timestamps
(`sys-uptime` for NetFlow v9, `absolute` for IPFIX), with the IPFIX record
also collecting `flow sampler`. Monitors ran in both directions on every
interface, with a 60-second active and 15-second inactive timeout and
60-second template and option timeouts.

The IOSv Flexible NetFlow records matched ToS or traffic class, protocol,
addresses, ports, input interface and direction, and collected `flow
sampler`, next hop, TCP flags, output interface, 32-bit byte and packet
counters and `sys-uptime` first and last timestamps, on ingress with a
30-second active and 15-second inactive timeout. The classic NetFlow
router ran `ip flow ingress`, then `flow-sampler` on the same interface,
with a one-minute active timeout and one-minute template and options
timeouts.

## Addresses

No capture holds an address of the network it came from. Every address
is moved into a documentation range (RFC 5737, RFC 3849), keeping its
host bits:

| Was | Now |
|---|---|
| the lab's management network | `192.0.2.0/24` |
| the collector, and the NTP servers the devices used | `198.51.100.0/24` |
| the lab's router links, loopbacks and LANs | `203.0.113.0/24` |
| IPv6 link-local addresses | `2001:db8:fe80::/64` |

The IOSv routers' IPv6 addresses were in `2001:db8::/32` from the start.

Multicast, broadcast and 0.0.0.0 are kept. The Ethernet and IP headers
are rebuilt around each payload, so no MAC address survives either.
`TestCorpus` fails on any address in a capture's flows or datagram
headers outside these ranges.

## Adding a capture

1. Capture on the collector's host, a few minutes per device, with
   templates and options records inside the window (they repeat at the
   device's template timeout):

   ```
   tcpdump -i <iface> -s 0 -w raw.pcap 'udp and (port 2055 or port 4739 or port 6343)'
   ```

2. Keep one exporter and window, and move its addresses:

   ```
   go run ./internal/corpus/import -in raw.pcap \
     -out testdata/pcap/<vendor>/<model>-<os>-<export>.pcap \
     -source <exporter> -from <RFC 3339> -to <RFC 3339> \
     -rewrite <prefix>=192.0.2.0/24,<prefix>=198.51.100.0/24,...
   ```

   It rewrites the addresses the capture really holds (datagram ends,
   sFlow agents, flows' addresses, and options records' address elements
   and NetFlow v9 System scopes) wherever they appear in the payload, then
   replays both versions and refuses the result unless they decode and map
   to the same records apart from the moved addresses. It refuses one that
   still holds an address outside documentation ranges, and names it, so
   a missing rewrite shows. It does not read enterprise-specific fields:
   for a new vendor, check its options records by hand.

3. Write the golden file, read it, and commit both:

   ```
   go test ./internal/corpus -update
   ```

4. Add what the capture taught to docs/quirks.md, and pin it in
   `TestCorpusFindings` so a later golden rewrite cannot lose it.

Never commit a raw capture.
