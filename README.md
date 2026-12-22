# flowsvc

A flow collection service: NetFlow v5/v9, IPFIX and sFlow v5 in, typed
`flow.v1` records on NATS JetStream, enriched flows in ClickHouse, and a
versioned query API out. It shares its NATS, TLS, health and logging code
with [Vantage](https://github.com/jp2195/vantage) through
[netkit](https://github.com/jp2195/netkit), and is built, released and
deployed on its own.

**Status: ingest, query and the flow UI work; derived events are new.** `flow-collector`,
`flow-writer` and `flowctl` take flows from UDP to ClickHouse. `flow-api`
answers time-series, top-N and Sankey queries (`POST /v1/query/timeseries`,
`/topn`, `/sankey`) behind bearer tokens, from the rollups where they can
and raw flows where they must, and pages through raw flows
(`GET /v1/flows`); `GET /v1/dimensions` lists what a query may ask for (and
`/v1/dimensions/{dim}/values` completes a value as it is typed), and
`/v1/openapi.yaml` is the contract. Each token has its own
request limit, and queries run as one read-only ClickHouse user under its
settings profile and quota: see [docs/api-access.md](docs/api-access.md). `/v1/reference/*` lists
reference data and its import history, and lets a token with `role:
editor` add, change, remove and import it, each change recorded under the
token's name; it uses a connection of its own as a `flow_ref` user
(`reference_clickhouse_dsn`). `/v1/reference/coverage` says how much traffic
that reference data describes, and which busy address blocks it misses.
`/v1/exporters` lists every exporter seen in traffic with its rates,
protocols, sampling rates and state (sending, silent, no sampling rate,
missing templates), `/v1/exporters/{ip}` adds a flows-per-second series and
`/v1/exporters/{ip}/interfaces` its interfaces' rates and 95th percentiles;
templates and decode errors come from each collector's `/status`, listed in
flow-api's `collector_status_urls`.

`POST /v1/exports` has ClickHouse write a search's raw flows, up to a week,
to a Parquet or CSV file in object storage in the background, followed at
`GET /v1/exports/{id}`: see [docs/exports.md](docs/exports.md).
`/v1/saved-queries` keeps saved views of the flow UI for everyone, a name
and the view's link, in `flows.saved_queries` through the same reference
connection; any token may save one, and its creator or an editor change or
delete it.

`linked_modules` names the other modules the flow UI links to by the
cross-module URL contract: with Vantage's routing module listed as
`{id: routing, url: https://vantage.example.com}`, an AS reads as a link to
`/routing/as/<asn>` and a filtered prefix to `/routing/prefix/<prefix>`.
flow-api asks each module's own `GET /v1/module` at startup and every five
minutes, sending its `token` if one is set, and `/v1/module` lists only those
that answered with their id, so no link points at a module that is off.

| Command | Role |
|---|---|
| `flow-collector` | UDP ingest: decode, map to `flow.v1`, batch, publish to JetStream |
| `flow-writer` | JetStream to ClickHouse, columnar inserts, ack after commit |
| `flow-api` | versioned query API (OpenAPI 3.1), and the flow UI embedded at `/` |
| `flow-events` | derived events, as CloudEvents on JetStream, for other systems to act on |
| `flowctl` | schema and stream provisioning, synthetic traffic, pcap replay, debugging |

## Dev stack

`docker-compose.dev.yml` runs the whole ingest path on a laptop: NATS,
ClickHouse with the schema applied, `flow-collector`, `flow-writer`,
`flow-api`, `flow-events`, three synthetic exporters (`flowctl gen`, IPFIX, NetFlow v9 and
v5, about 3,000 flows/s together), Prometheus and Grafana.

```
docker compose -f docker-compose.dev.yml up -d --build
```

Grafana is at http://127.0.0.1:3000 (anonymous viewer; admin password
`flowsvc`) with five dashboards: **ingest health** (Prometheus), and **top
talkers**, **interfaces**, **AS traffic** and **site to site** (ClickHouse,
as a user with the read-only `flow_read` role). Sites and interface names
appear once there is reference data: `flowctl ref` adds it. The collector
listens on UDP 2055, 4739 and 6343 for real exporters too, though on Docker
Desktop every LAN exporter arrives from the same NATed address, so use a
Linux host for those. Every host port moves with an environment variable
when another stack holds it: `FLOWSVC_NATS_PORT`, `FLOWSVC_CH_NATIVE_PORT`,
`FLOWSVC_GRAFANA_PORT` and the rest at the top of each service.

`flow-api` is at http://127.0.0.1:9482, the UI at its root (sign in with the
token below; see [ui/README.md](ui/README.md)), and the API with the stack's
token:

```
curl -H 'Authorization: Bearer flowsvc-dev-token' http://127.0.0.1:9482/v1/query/timeseries -d '{
  "time_range": {"from": "2026-12-01T00:00:00Z", "to": "2026-12-01T01:00:00Z"},
  "granularity": "1m", "metric": "bps", "dimensions": ["src_as"], "limit": 5}'
```

`make test` runs against the stack's ClickHouse as it is
(`FLOWSVC_TEST_CLICKHOUSE_ADDR=127.0.0.1:$FLOWSVC_CH_NATIVE_PORT` if you
moved it). `docker compose -f docker-compose.dev.yml down -v` removes the
stack and its data.

`make loadtest` runs the same stack under load and checks it against the
performance targets; see [docs/measurements.md](docs/measurements.md).

### Replaying a capture

`flowctl replay` sends an exporter's datagrams from a packet capture
(`tcpdump -w`, or Wireshark's pcapng) to a collector, at the capture's own
pace:

```
flowctl replay -pcap router.pcap -list
flowctl replay -pcap router.pcap -target 127.0.0.1:2055 -exporter 192.0.2.1 -speed 4 -loop 0
```

`-list` shows the exporters a capture holds. Every replayed datagram comes
from the host running flowctl, and the collector keeps templates per source
address, so replay runs one exporter at a time; with several in the
capture, choose one with `-exporter`. `-speed 0` sends as fast as possible,
`-loop 0` repeats until interrupted, and `-port` keeps only datagrams sent
to one UDP port. IP fragments are reassembled. Rows are stamped with the
collector's clock, so an old capture still lands inside the table's TTL.

## Running

On Kubernetes, use the [Helm chart](deploy/helm/README.md), which does what
this section describes. It takes a ClickHouse and a NATS you run.

Provision the streams (FLOWS and its writer consumer, and FLOW_EVENTS;
`-events-max-age`, default 7 days, sets how long events are kept), and the
ClickHouse schema and roles, once per deployment and again for each new
version:

```
flowctl streams apply -nats nats://nats:4222 -max-bytes 107374182400 -replicas 3
flowctl schema apply -clickhouse clickhouse://admin@clickhouse:9000/flows -clickhouse-password-file admin-password
```

`schema apply` connects as a user that may create databases, users and roles.
It creates the database, or runs the files of `deploy/clickhouse/migrations/`
that an older one lacks. `flow-writer` may keep running if it writes as a user
holding the `flow_writer` role: the role may not insert while a migration
runs, and the flows wait on JetStream.

Where the NATS server knows its clients, by certificate or password,
[deploy/nats/permissions.conf](deploy/nats/permissions.conf) holds each
process to what it needs.

Where the server has a cold volume (an S3 bucket, say), apply
`deploy/clickhouse/storage/tiered.sql` as well: hourly rollups older than 30
days move there. It needs the storage policy `flowsvc_tiered`;
`deploy/clickhouse/storage/storage.example.xml` is one to start from.

Flows are kept 14 days in `raw`, 90 days by the minute in `rollup_1m` and two
years by the hour in `rollup_1h`; `ALTER TABLE ... MODIFY TTL` changes any of
them. On a network whose traffic spans many ASes the rollups can take more
disk than `raw`: [docs/measurements.md](docs/measurements.md#storage) has the
sizes.

An exporter that meters flows both entering and leaving its interfaces reports
most of them twice. The API and the dashboards count each once. SQL of your own
that adds up `raw` or a rollup must do the same, with the condition that
`schema.sql` gives at `flows.ingress_metered`.

Traffic that crosses several exporters is counted once by each, so a total
over all of them is not the traffic of the network: filter by exporter, or by
the interfaces at its edge.

`roles.sql` is not optional: it creates `flowsvc_dict`, the password-less,
localhost-only, read-only user the dictionaries read as, and grants the
writer's role what `ingest_mv` needs. `flow-writer` refuses a database at
another schema version, or whose dictionaries do not load. Give `flowctl
streams apply` the flags it was given before when running it again: it brings
the writer's consumer to the current defaults.

Flows are enriched at insert time from reference data flowsvc keeps itself
(`ref_prefixes` for sites and roles, `ref_devices` for exporter names,
`ref_interfaces` for interface names), entered in flowsvc or brought in by an
importer, and from the RIB in `rib_routes`. With none of it, flows keep the
exporter's AS numbers and empty names.

`flowctl ref` edits that reference data, as a user with the `flow_ref` role:

```
flowctl ref set prefix 192.0.2.0/24 -site dc1 -role servers
flowctl ref set device 192.0.2.1 -name edge-1 -site dc1
flowctl ref set interface 192.0.2.1 7 -name xe-0/0/1 -speed-bps 10000000000
flowctl ref import prefixes ipam.csv -source ipam
flowctl ref list prefixes
```

`set` and `delete` edit an operator's rows, which win over any import of the
same key. `import` takes CSV with a header row, or JSON Lines, using the
table's column names (`prefix,site,role`; `exporter_ip,name,site,role`;
`exporter_ip,if_index,name,description,speed_bps`), and makes the file the
whole of that source's data: what it no longer holds drops out. `list` shows
every row that counts, the one flows use first for each key, and who last
changed it. Every write records its author: `flowctl` unless `-by NAME`
says who.

`flowctl ref sync netbox -url https://netbox.example.com -token-file token`
imports from NetBox's REST API as the source `netbox`: prefixes with the
slug of their site (scope, in NetBox 4.2 and later) and role, devices by
their primary addresses with name, site and role, and interfaces whose
ifIndex is in an integer custom field (`-ifindex-field`, default `ifindex`).
Run it on a schedule. A key NetBox holds twice (a prefix in two VRFs, an
address primary on two devices) is skipped and reported, and a kind NetBox
returns none of keeps what was imported before unless `-allow-empty`.

Where Vantage writes to the same ClickHouse, apply
`deploy/clickhouse/feeds/rib_vantage.sql` too: every 60 s it replaces
`rib_routes` with one reference router's current Loc-RIB, so flows the
exporter sent without AS numbers get them from routing. It takes the lowest
router address with a full table, unless you name one in the file. If that
router's session drops, the next one takes its place; with none left, or
Vantage gone, the last RIB stays. It needs Vantage's schema version 3 or
later. To replace a feed applied before, `DROP VIEW flows.rib_feed` first.

`flow-writer -config writer.yaml`, where every key is optional:

```yaml
nats_url: nats://nats:4222
nats_tls: {ca_file: /tls/ca.crt, cert_file: /tls/tls.crt, key_file: /tls/tls.key}
clickhouse_dsn: clickhouse://flowsvc_writer@clickhouse:9000/flows
clickhouse_password_file: /secrets/clickhouse-password
metrics_listen: 0.0.0.0:9481   # /metrics, /healthz, /readyz (not ready while inserts fail)
batch_rows: 50000              # rows per insert
batch_wait: 1s                 # or this long after a block's first batch
fetch_size: 100
log_level: info
log_format: text
```

Every ClickHouse DSN, `flow-api`'s, `flow-events`' and `flowctl`'s included,
takes two parameters. `?secure=true` connects over TLS (port 9440 unless the
DSN names one) and verifies the server's certificate against the system's
roots; `&ca_file=/tls/ca.crt` verifies it against that file instead. Any
other parameter is refused.

flow-writer refuses to start without the consumer, or against a database
whose `schema_version` it does not expect. Replicas share the consumer.

## Derived events

`flow-events` watches the flows ClickHouse holds and publishes what changes
as CloudEvents 1.0, structured JSON (`Content-Type:
application/cloudevents+json`), on the `FLOW_EVENTS` stream that `flowctl
streams apply` provisions, one subject per type:

| Subject | When |
|---|---|
| `events.flow.v1.exporter_silent` | an exporter that sent flows in the last 24 h has sent none for 10 minutes; once |
| `events.flow.v1.exporter_resumed` | an exporter reported silent sends again |
| `events.flow.v1.top_talker_shift` | an AS entered or left the top 10 source or destination ASes by bits/s, a 15-minute window against the one before |
| `events.flow.v1.site_traffic_change` | bits/s from one site to another moved by half or more against the same 15 minutes a week earlier, either side at least 10 Mb/s; once per change |

Windows are fixed (they start at whole multiples of their length), each
judged once, two minutes after it ends and once every flow of it is stored:
a stopped `flow-writer` delays events and causes none. Every
event's `id` is derived from what it reports and is its message's
`Nats-Msg-Id`: a retry or a second replica stores nothing twice. On start,
flow-events reads back the events `FLOW_EVENTS` holds (7 days by default),
so a restart neither repeats a silent event nor loses a resumed one, and the
windows it missed are judged, up to a day back. It reads as a `flow_read` user and writes no table.
[docs/events.md](docs/events.md) is the contract: the envelope, each type's
data, delivery and versioning, with the JSON Schema every event is valid
against in `events/schema/events.v1.json`.

`flow-events -config events.yaml`, where every key is optional:

```yaml
nats_url: nats://nats:4222
nats_tls: {ca_file: /tls/ca.crt, cert_file: /tls/tls.crt, key_file: /tls/tls.key}
clickhouse_dsn: clickhouse://flowsvc_events@clickhouse:9000/flows
clickhouse_password_file: /secrets/clickhouse-password
metrics_listen: 0.0.0.0:9484   # /metrics, /healthz, /readyz
source: /flowsvc               # every event's CloudEvents source
exporter_silence: {after: 10m, seen_within: 24h, every: 1m}
top_talkers: {window: 15m, settle: 2m, limit: 10}
site_traffic: {window: 15m, settle: 2m, baseline: 168h, min_change: 0.5, min_bps: 10000000}
log_level: info
log_format: text
```

`flow-collector -config collector.yaml`:

```yaml
collector_id: edge-1          # default: $COLLECTOR_ID, or the host name
nats_url: nats://nats:4222
listeners:                    # default: 2055, 4739 and 6343, one socket per vCPU each
  - {addr: ":2055"}
recv_buffer: 33554432         # SO_RCVBUF; raise net.core.rmem_max to match
exporters: [192.0.2.0/24]     # allowlist; without it every source is accepted
sampling_rates: {192.0.2.9: 512}   # overrides what the device exports
batch_records: 1000
batch_max_age: 200ms
max_pending: 16384            # batches awaiting their ack; past it, batches are dropped and counted
max_pending_bytes: 67108864   # the same, by size
template_expiry: 6h           # forget what an exporter has not resent in this long
sampling_expiry: 6h
state_file: /var/lib/flowsvc/state.json   # keeps templates and sampling rates across a restart
metrics_listen: 0.0.0.0:9480  # /metrics, /healthz, /readyz, /status
```

An exporter must always reach the same collector, because its templates
live in that process: run collectors with host networking, or behind a load
balancer that keeps the source address. `/status` lists every exporter with
its protocol, templates, sampling rate, counts and errors.

Without `state_file` a restarted collector cannot decode an exporter's
NetFlow v9 or IPFIX until the exporter resends its templates, which many do
only every 30 minutes; those flows are lost, and counted in
`flowsvc_collector_template_missing_total`. Put the file on storage that
outlives the process and belongs to one collector.

Every daemon serves Prometheus metrics at `/metrics` on its `metrics_listen`.
[alerts.yaml](deploy/helm/flowsvc/files/alerts.yaml) has alert rules on them.

Every flow the collector drops is counted by reason in
`flowsvc_collector_dropped_flows_total`, and every one it stores with
something missing in `flowsvc_collector_parse_flags_total`:

| `parse_flags` | The flow's |
|---|---|
| `sampling_unknown` | counts are not scaled: its sampling rate is not known |
| `no_byte_count` | bytes are 0: its record has no byte count the collector knows |
| `counter_overflow` | bytes or packets are 0: scaled, they were more than any one flow carries (2^53) |
| `biflow_reverse` | record described both directions, and this is the second; nothing is missing |
| `sflow_header_truncated`, `sflow_header_unparsed` | addresses or ports may be missing: the sampled header ended early, or is of a protocol the collector does not read |

## Development

```
make check      # build, vet, gofmt, unit tests (RACE=1 for the race detector)
make test       # the tests with the race detector, as CI runs them
make generate   # regenerate Go code from proto/ (pinned buf and protoc-gen-go)
make fuzz       # every Fuzz target, FUZZTIME each (default 30s)
make build      # every command into bin/
make images     # the container images
make chart-check # lint and render the Helm chart, test the alert rules
make chart-test # install the chart in a throwaway k3d cluster
make ui         # build the UI into webui/dist, then `make build` embeds it
make ui-test    # the UI's tests
make ui-gen     # regenerate the UI's API client from api/openapi.yaml
```

Go's version comes only from `go.mod`'s `toolchain` line. CI and the
Dockerfiles read it from there, and `make go-versions` fails if anything else
sets it.

Commits follow Conventional Commits. To release, set `version` and
`appVersion` in `deploy/helm/flowsvc/Chart.yaml`, merge that, and push the tag
`vX.Y.Z` on that commit: `.github/workflows/release.yml` publishes the images,
the chart and flowctl.

## License

Apache-2.0. See [LICENSE](LICENSE).
