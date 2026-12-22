# The flowsvc Helm chart

Runs `flow-collector`, `flow-writer`, `flow-api` with the UI, and
`flow-events`, and two Jobs that keep the ClickHouse schema and the JetStream
streams at the version the chart ships.

It deploys neither ClickHouse nor NATS. Both hold data that outlives a
release, and where Vantage runs, both are there already.

## Before the first install

**ClickHouse**, tested with 26.8, with these users. Run this as an
administrator, with passwords of your own:

```sql
CREATE ROLE IF NOT EXISTS flow_writer;
CREATE ROLE IF NOT EXISTS flow_read;
CREATE ROLE IF NOT EXISTS flow_export;
CREATE ROLE IF NOT EXISTS flow_ref;

CREATE USER flowsvc_writer IDENTIFIED BY 'CHANGE-ME-writer';
GRANT flow_writer TO flowsvc_writer;
CREATE SETTINGS PROFILE flowsvc_api SETTINGS
    readonly = 2,
    max_execution_time = 30 CONST,
    max_memory_usage = 4000000000 CONST,
    max_rows_to_read = 2000000000 CONST;
CREATE USER flowsvc_api IDENTIFIED BY 'CHANGE-ME-api' SETTINGS PROFILE 'flowsvc_api';
GRANT flow_read, flow_export TO flowsvc_api;
CREATE USER flowsvc_ref IDENTIFIED BY 'CHANGE-ME-ref';
GRANT flow_ref TO flowsvc_ref;
CREATE USER flowsvc_events IDENTIFIED BY 'CHANGE-ME-events' SETTINGS readonly = 2;
GRANT flow_read TO flowsvc_events;
```

The profile bounds what one query from the API or the UI may cost; choose the
limits to suit your server. [API access and limits](../../docs/api-access.md)
explains them and adds an hourly quota.

The schema Job gives the roles their rights. It connects as a fifth user,
`clickhouse.users.admin`, which must be able to create databases, users and
roles; the daemons never see its password.

```bash
kubectl -n flowsvc create secret generic flowsvc-clickhouse-users --from-literal=admin=... --from-literal=writer=... --from-literal=api=... --from-literal=ref=... --from-literal=events=...
```

**NATS** with JetStream, tested with 2.15: three servers, unless
`streamsJob.replicas` is 1. The chart expects mutual TLS and a certificate
for each client, in Secrets with the keys `ca.crt`, `tls.crt` and `tls.key`,
which is what a cert-manager `Certificate` writes. Give them the subjects
`CN=flowctl`, `CN=flow-collector`, `CN=flow-writer` and `CN=flow-events`, and
no DNS names, and the server can hold each to what it needs with
[permissions.conf](../nats/permissions.conf). `nats.tls.enabled: false` turns
TLS off; anything that can reach NATS can then write flows and read them.

To use the NATS that Vantage's chart runs, let flowsvc's pods through its
NetworkPolicy with `networkPolicy.nats.extraIngress` there.

## Install

```yaml
# values.yaml
clickhouse:
  host: clickhouse.example.internal
  existingSecret: flowsvc-clickhouse-users
nats:
  url: nats://nats.example.internal:4222
  tls:
    secrets: {streams: flowctl-tls, collector: flow-collector-tls, writer: flow-writer-tls, events: flow-events-tls}
collector:
  config:
    exporters: [192.0.2.0/24]
api:
  tokens:
    - {name: ops, token: "...", role: editor}
```

```bash
helm install flowsvc oci://ghcr.io/jp2195/charts/flowsvc --namespace flowsvc --create-namespace --values values.yaml
```

From a checkout, `deploy/helm/flowsvc` in place of the `oci://` address, with
`image.registry` and `image.tag` naming images you built (`make images`).

`values.yaml` in the chart documents every value. Anything a daemon's
configuration file takes (the [README](../../README.md#running) lists it) goes
under that daemon's `config`.

Where Vantage writes to the same ClickHouse, apply
`deploy/clickhouse/feeds/rib_vantage.sql` yourself: the chart does not know
whether it does.

## Getting flows to the collector

An exporter is known by its address, and its templates live in the collector
that received them. So nothing on the way may rewrite the source address, and
all of an exporter's datagrams must reach the same collector.

- **LoadBalancer**, the default. The Service sets `externalTrafficPolicy:
  Local` and `ClientIP` affinity. MetalLB honors the first. Cilium's L2 announcements do not: pin the collector
  (`collector.nodeSelector`) to the node that announces the address.
- **Host network**: `collector.hostNetwork: true` and
  `collector.service.enabled: false`. Exporters send to the nodes the
  collectors run on, so pin those too, and send each exporter to one.

Check `/v1/exporters` or the Exporters page once flows arrive: one exporter
with a node's address is every exporter behind a rewritten one.

The kernel drops what a full receive buffer cannot take. The collector asks
for 32 MiB, and the node's `net.core.rmem_max` caps that. Raise it there; a
pod cannot.

## Upgrades

`helm upgrade` runs the schema Job when there is a new schema. `flow-writer`
need not be stopped: the Job takes its right to insert while a migration runs,
and the flows wait on JetStream. The new daemons restart until the Job is
done, and the old ones run until then. If the Job fails, its log says why;
writing stays paused until it succeeds.

Read the new files in `deploy/clickhouse/migrations/` first: each says what it
does to the rows already there.

With `schemaJob.enabled: false`, run `flowctl schema apply` yourself before each
upgrade.

## Monitoring

`metrics.serviceMonitor.enabled` and `metrics.prometheusRule.enabled` hand the
metrics and the alert rules to the Prometheus Operator; set their `labels` to
what yours selects by. Without the operator, scrape each Service's `metrics`
port and load [alerts.yaml](flowsvc/files/alerts.yaml) as a rule file.

## Uninstalling

`helm uninstall` leaves the collectors' state volumes, the database and the
streams.
