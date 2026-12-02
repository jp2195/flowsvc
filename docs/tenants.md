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

## Creating a tenant

Run this as an administrator, once per tenant, after `schema.sql` and
`roles.sql`. Replace `noc` with the tenant's name and `CHANGE-ME` with its
password, and choose the limits; the ones below are a starting point for a
dashboard tenant. `flow-api`'s check against this file applies it as it
stands, with only those substitutions.

```sql
CREATE SETTINGS PROFILE IF NOT EXISTS flowsvc_tenant_noc SETTINGS
    readonly = 1,
    max_execution_time = 30,
    max_memory_usage = 4000000000,
    max_rows_to_read = 2000000000;
CREATE USER IF NOT EXISTS flowsvc_noc IDENTIFIED BY 'CHANGE-ME' SETTINGS PROFILE 'flowsvc_tenant_noc';
GRANT flow_read TO flowsvc_noc;
SET DEFAULT ROLE flow_read TO flowsvc_noc;
CREATE QUOTA IF NOT EXISTS flowsvc_tenant_noc FOR INTERVAL 1 hour MAX queries = 3600, read_rows = 1000000000000 TO flowsvc_noc;
```

`readonly = 1` belongs in the profile: `flow-api` sets no settings of its
own, and a tenant's user must never write. To change a limit later, `ALTER
SETTINGS PROFILE` or `ALTER QUOTA`; `flow-api` needs no restart.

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
tokens:
  - name: ops
    token: ...
    role: editor
  - name: noc-grafana
    token: ...
    tenant: noc
```

A token's `role` is `reader` unless it says `editor`. Readers query and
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
