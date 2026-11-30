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
