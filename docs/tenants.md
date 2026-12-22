# Tenants

Every `flow-api` token belongs to a tenant, and a tenant's queries run as
its own ClickHouse user. The limits on what one tenant can ask of the
database are therefore ClickHouse's own, enforced by the server rather than
by `flow-api`:

- a **settings profile** caps one query: how long it runs, how much memory
  it uses and how many rows it reads;
- a **quota** caps a tenant over time: how many queries, and how many rows,
  in an interval.

`flow-api` adds two of its own, per tenant:

- a **request limit**: query requests a second, with a burst, across all
  the tenant's tokens (10 a second, burst 20, unless set);
- a **response cache**: the same query from the same tenant within 30
  seconds is answered without asking ClickHouse, so a dashboard open on
  several screens costs one query per refresh. Raw flow pages are never
  cached, and every request, cached or not, counts against the request
  limit.

When ClickHouse stops a query at a profile limit, `flow-api` answers 422
`limit_exceeded` and names the limit. When the request limit refuses a
request it answers 429 `rate_limited` with `Retry-After`; when a quota is
used up, or the tenant has too many queries running, it answers 429 without
one, since when a quota's interval ends is ClickHouse's to know. None of
these answers carries ClickHouse's own message.

**A tenant is a set of limits, not a wall.** Unless you say otherwise, every
tenant can read every flow, and the names, sites and interfaces of the whole
network. That suits teams of one organization. For tenants that must not see
each other's traffic, such as customers, add what
[Keeping tenants apart](#keeping-tenants-apart) describes.

## Creating a tenant

Run this as an administrator, once per tenant, after `schema.sql` and
`roles.sql`. Replace `noc` with the tenant's name and `CHANGE-ME` with its
password, and choose the limits; the ones below are a starting point for a
dashboard tenant. `flow-api`'s check against this file applies it as it
stands, with only those substitutions.

```sql
CREATE SETTINGS PROFILE IF NOT EXISTS flowsvc_tenant_noc SETTINGS
    readonly = 2,
    max_execution_time = 30 CONST,
    max_memory_usage = 4000000000 CONST,
    max_rows_to_read = 2000000000 CONST;
CREATE USER IF NOT EXISTS flowsvc_noc IDENTIFIED BY 'CHANGE-ME' SETTINGS PROFILE 'flowsvc_tenant_noc';
GRANT flow_read, flow_export TO flowsvc_noc;
SET DEFAULT ROLE flow_read, flow_export TO flowsvc_noc;
CREATE QUOTA IF NOT EXISTS flowsvc_tenant_noc FOR INTERVAL 1 hour MAX queries = 3600, read_rows = 1000000000000 TO flowsvc_noc;
```

A tenant's user never writes a table. `readonly = 2` forbids it whatever
the grants, and `flow_read` grants only reads. It is 2 and not 1 for
exports: an export is written by `INSERT INTO FUNCTION s3(...)`, which needs
a temporary table, and `readonly = 1` forbids those. `flow_export` grants
that and, once a deployment sets exports up, writing to the export bucket
and nothing else ([exports](exports.md)). `readonly = 2` also lets a query
change settings, so the limits are `CONST`: `flow-api` sets no settings of
its own, and nothing the user sends can raise them. To change a limit later,
`ALTER SETTINGS PROFILE` or `ALTER QUOTA`; `flow-api` needs no restart.

An export is a query like any other here: the profile's limits bound it,
including `max_execution_time`, and it counts against the quota. A tenant
that exports a week of raw flows needs limits to match.

A tenant created before exports existed has `readonly = 1` and no
`flow_export`; its exports fail, saying so, until it is given both:

```sql
ALTER SETTINGS PROFILE flowsvc_tenant_noc SETTINGS readonly = 2, max_execution_time = 30 CONST,
    max_memory_usage = 4000000000 CONST, max_rows_to_read = 2000000000 CONST;
GRANT flow_export TO flowsvc_noc;
SET DEFAULT ROLE flow_read, flow_export TO flowsvc_noc;
```

## Keeping tenants apart

Two things together limit what a tenant sees.

A ClickHouse row policy limits its flows. It applies to everything the
tenant's user reads: queries, exports, and the interfaces and exporters
`flow-api` lists. Put it on `raw` and on both rollups, with one condition on
columns all three have: `exporter_ip`, `in_if`, `out_if`, `src_as`, `dst_as`,
`src_site` and `dst_site`. This one shows `noc` the traffic of one site:

```sql
CREATE ROW POLICY IF NOT EXISTS flowsvc_tenant_noc ON flows.raw, flows.rollup_1m, flows.rollup_1h
    USING src_site = 'ams1' OR dst_site = 'ams1' TO flowsvc_noc;
```

A user no policy names still sees every row, which is ClickHouse's default
(`users_without_row_policies_can_read_rows`); check that the server's
configuration has not turned it off, or every other user will see nothing.
Sites are written with each flow as it is stored, so a policy on them does
not cover flows stored before the site was in the reference data.

`reference: false` on the tenant in `flow-api`'s configuration refuses its
tokens the reference data (`/v1/reference/prefixes`, `devices`, `interfaces`
and `imports`), which describes the whole network whatever the row policy.
Names of the exporters and sites in the tenant's own flows still show in its
answers.

What still crosses: `/v1/exporters` gives, for an exporter in the tenant's
flows, the collector's counts of all it sends. Leave `collector_status_urls`
unset on a `flow-api` whose tenants must not know that.

## Configuring flow-api

The top-level `clickhouse_dsn` is the `default` tenant, which every token
without a `tenant` belongs to. Each further tenant names its own DSN:

```yaml
clickhouse_dsn: clickhouse://flowsvc_api@clickhouse:9000/flows
clickhouse_password_file: /run/secrets/flowsvc-api
tenants:
  - name: noc
    clickhouse_dsn: clickhouse://flowsvc_noc@clickhouse:9000/flows
    clickhouse_password_file: /run/secrets/flowsvc-noc
    clickhouse_max_conns: 4
    requests_per_second: 2
    burst: 10
    reference: false          # unset, the tenant may read the reference data
tokens:
  - name: ops
    token: ...
    role: editor
  - name: noc-grafana
    token: ...
    tenant: noc
```

Tokens are at least 16 bytes long; generate one with
`openssl rand -hex 32`. A token's `role` is `reader` unless it says `editor`. Readers query and
read reference data; editors may also change reference data, and each
change is recorded under the token's name. A tenant limits queries, not
who may edit.

The default tenant's request limit is the top-level `requests_per_second`
and `burst`; `requests_per_second: 0` turns a tenant's limit off, and a
burst left unset is twice the rate. `query_cache_ttl` (default `30s`, `0`
for none) applies to every tenant.

Each tenant gets its own connection pool (`clickhouse_max_conns`, default
8), and `flow-api` checks every tenant's connection and schema version when
it starts, so a wrong password or a missing grant stops it there rather than
on a tenant's first query.
