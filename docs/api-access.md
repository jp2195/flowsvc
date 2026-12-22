# API access and limits

Every `flow-api` token reads the same flows, reference data, saved queries
and exports. What tokens differ in is their role, and what bounds them is
one request limit each and the limits of the one ClickHouse user every
query runs as.

## Tokens

```yaml
clickhouse_dsn: clickhouse://flowsvc_api@clickhouse:9000/flows
clickhouse_password_file: /run/secrets/flowsvc-api
requests_per_second: 10
burst: 20
tokens:
  - name: ops
    token: ...
    role: editor
  - name: grafana
    token: ...
```

Tokens are at least 16 bytes long; generate one with
`openssl rand -hex 32`. Give each person or program its own: the name is
what `flow-api` records with a change, a saved query and an export.

A token's `role` is `reader` unless it says `editor`. Readers query, read
reference data, export flows and save queries; editors may also change
reference data, and change or delete a query someone else saved.

## Request limit and cache

- The **request limit** is each token's own: 10 query requests a second
  with a burst of 20, unless `requests_per_second` and `burst` say
  otherwise. A busy dashboard uses up its own limit and nobody else's.
  `requests_per_second: 0` turns the limit off, and a burst left unset is
  twice the rate.
- The **response cache** is shared: the same query asked again within
  `query_cache_ttl` (default `30s`, `0` for none), with any token, is
  answered without asking ClickHouse, so a dashboard open on several
  screens costs one query per refresh. Raw flow pages are never cached, and
  every request, cached or not, counts against its token's limit.

## The ClickHouse user

Queries run as the user in `clickhouse_dsn`, so what one query may cost is
ClickHouse's to enforce:

- a **settings profile** caps one query: how long it runs, how much memory
  it uses and how many rows it reads;
- a **quota** caps all of them together over time.

The [Helm chart's guide](../deploy/helm/README.md) creates this user and its
profile, and there only the quota below is left to add. Otherwise run this
as an administrator, after `schema.sql` and `roles.sql`. Replace
`CHANGE-ME` with the password and choose the limits; the ones below are a
starting point. The tests apply it as it stands, with only names, password
and limits substituted.

```sql
CREATE SETTINGS PROFILE IF NOT EXISTS flowsvc_api SETTINGS
    readonly = 2,
    max_execution_time = 30 CONST,
    max_memory_usage = 4000000000 CONST,
    max_rows_to_read = 2000000000 CONST;
CREATE USER IF NOT EXISTS flowsvc_api IDENTIFIED BY 'CHANGE-ME' SETTINGS PROFILE 'flowsvc_api';
GRANT flow_read, flow_export TO flowsvc_api;
SET DEFAULT ROLE flow_read, flow_export TO flowsvc_api;
CREATE QUOTA IF NOT EXISTS flowsvc_api FOR INTERVAL 1 hour MAX read_rows = 10000000000000 TO flowsvc_api;
```

The quota counts rows read, not queries: every token shares it, so a cap on
the number of queries would let one dashboard use up everyone's.

This user never writes a table. `readonly = 2` forbids it whatever the
grants, and `flow_read` grants only reads. It is 2 and not 1 for exports: an
export is written by `INSERT INTO FUNCTION s3(...)`, which needs a temporary
table, and `readonly = 1` forbids those. `flow_export` grants that and, once
a deployment sets exports up, writing to the export bucket and nothing else
([exports](exports.md)). `readonly = 2` also lets a query change settings,
so the limits are `CONST`: `flow-api` sets no settings of its own, and
nothing sent as this user can raise them. To change a limit later,
`ALTER SETTINGS PROFILE` or `ALTER QUOTA`; `flow-api` needs no restart.

An export is a query like any other here: the profile's limits bound it,
including `max_execution_time`, and it counts against the quota. Exporting a
week of raw flows needs limits to match.

What `flow-api` itself records (reference data, saved queries, export jobs)
goes through a second connection, `reference_clickhouse_dsn`, as a user
holding `flow_ref`. `flow-api` checks both connections and the schema
version when it starts, so a wrong password or a missing grant stops it
there rather than on the first query.

## What a refused query answers

| Status | Code | When |
|---|---|---|
| 422 | `limit_exceeded` | ClickHouse stopped the query at a profile limit, which the message names |
| 429 with `Retry-After` | `rate_limited` | the token is over its request limit |
| 429 | `rate_limited` | the quota is used up, or too many queries are running; when its interval ends is ClickHouse's to know |

None of these carries ClickHouse's own message.
