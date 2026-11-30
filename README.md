# flowsvc

A flow collection service: NetFlow v5/v9, IPFIX and sFlow v5 in, typed
`flow.v1` records on NATS JetStream, enriched flows in ClickHouse, and a
versioned query API out. It shares its NATS, TLS, health and logging code
with [Vantage](https://github.com/jp2195/vantage) through
[netkit](https://github.com/jp2195/netkit), and is built, released and
deployed on its own.

**Status: early scaffold.** Every command builds and answers `-version`, and
nothing else exists yet.

| Command | Role |
|---|---|
| `flow-collector` | UDP ingest: decode, map to `flow.v1`, batch, publish to JetStream |
| `flow-writer` | JetStream to ClickHouse, columnar inserts, ack after commit |
| `flow-api` | versioned query API (OpenAPI 3.1) |
| `flowctl` | stream provisioning, synthetic traffic, pcap replay, debugging |

## Running

Provision the stream and the writer's consumer, and apply the ClickHouse
schema and roles, once per deployment:

```
flowctl streams apply -nats nats://nats:4222 -max-bytes 107374182400 -replicas 3
clickhouse-client --multiquery < deploy/clickhouse/schema.sql
clickhouse-client --multiquery < deploy/clickhouse/roles.sql
```

`flow-writer -config writer.yaml`, where every key is optional:

```yaml
nats_url: nats://nats:4222
nats_tls: {ca_file: /tls/ca.crt, cert_file: /tls/tls.crt, key_file: /tls/tls.key}
clickhouse_dsn: clickhouse://flow_writer@clickhouse:9000/flows
clickhouse_password_file: /secrets/clickhouse-password
metrics_listen: 0.0.0.0:9481   # /metrics, /healthz, /readyz
batch_rows: 50000              # rows per insert
batch_wait: 1s                 # or this long after a block's first batch
fetch_size: 100
log_level: info
log_format: text
```

flow-writer refuses to start without the consumer, or against a database
whose `schema_version` it does not expect. Replicas share the consumer.

## Development

```
make check      # build, vet, gofmt, unit tests (RACE=1 for the race detector)
make test       # the tests with the race detector, as CI runs them
make generate   # regenerate Go code from proto/ (pinned buf and protoc-gen-go)
make fuzz       # every Fuzz target, FUZZTIME each (default 30s)
make build      # every command into bin/
make images     # the three container images
```

Go's version comes only from `go.mod`'s `toolchain` line. CI and the
Dockerfiles read it from there, and `make go-versions` fails if anything else
sets it.

Commits follow Conventional Commits. Release Please turns them into release
pull requests and tags.

## License

Apache-2.0. See [LICENSE](LICENSE).
