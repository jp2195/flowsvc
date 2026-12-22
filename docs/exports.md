# Exports

`POST /v1/exports` writes every raw flow a flow search would page through,
for a time range of at most a week and a filter, to one Parquet or CSV file
in object storage. The export runs in the background; `GET
/v1/exports/{id}` follows it from `queued` through `running` to `done`, with
the file's key, rows and size, or `failed`, with the reason. `GET
/v1/exports` lists the tenant's exports of the last 30 days.

## How it works

`flow-api` never touches the file or the storage's credentials. It runs one
statement as the caller's tenant's ClickHouse user,

```sql
INSERT INTO FUNCTION s3(flowsvc_exports, filename = '<key>', format = 'Parquet')
SELECT ... FROM flows.raw WHERE ...
```

and ClickHouse writes the file to the S3-compatible storage the named
collection `flowsvc_exports` describes. So:

- the tenant's settings profile and quota bound an export as they bound its
  queries ([tenants](tenants.md)): an export that outgrows
  `max_execution_time` or `max_rows_to_read` fails, naming the limit;
- the bucket, endpoint and keys live in ClickHouse, in the named
  collection, and `flow-api` refers to it by name only;
- the key is `flow-api`'s choice, never the caller's:
  `<tenant>/<YYYY-MM-DD>/<id>.parquet` (or `.csv`) under the collection's
  URL, the tenant's name written as `~` and hex when it is not only letters,
  digits, `-` and `_`.

Each job's state is recorded in `flows.export_jobs` through `flow-api`'s
reference connection (`flow_ref`); tenants' users cannot read it. A
`flow-api` runs `exports_running` exports at once (default 2) and lets
`exports_waiting` more (default 8) wait for a slot, answering 429 past that.
Each tenant may use an equal share of both, and always one, so that one
tenant's exports never hold up another's: with two tenants and the defaults,
each runs one export at a time. Raise both settings with the number of
tenants. Each export has `export_timeout` (default 10m) from its request to its end.
An export running when its `flow-api` stops is recorded as failed when it
can be; otherwise it reads as failed a minute after its time is up.

## Setting it up

1. Create a bucket, or a prefix in one, and an access key that may write
   there. ClickHouse never needs to read or list it.
2. As a ClickHouse administrator who may manage named collections (a user
   with `named_collection_control`), create the collection and give the
   `flow_export` role (`roles.sql`) the right to write through it, and only
   under its URL. The URL ends in `/`; the regular expression matches it
   and anything after.

```sql
CREATE NAMED COLLECTION flowsvc_exports AS
    url = 'https://flows-exports.s3.example.com/flowsvc/' NOT OVERRIDABLE,
    access_key_id = 'EXAMPLE-KEY-ID' NOT OVERRIDABLE,
    secret_access_key = 'EXAMPLE-SECRET' NOT OVERRIDABLE;
GRANT NAMED COLLECTION ON flowsvc_exports TO flow_export;
GRANT WRITE ON S3('https://flows-exports\\.s3\\.example\\.com/flowsvc/.*') TO flow_export;
```

   `NOT OVERRIDABLE` keeps a query from pointing the collection elsewhere.
   The collection must not point at the ClickHouse server itself.
3. Give each tenant's user `flow_export` and `readonly = 2`, as
   [tenants](tenants.md) shows; the default tenant's user too.
4. Set `export_named_collection: flowsvc_exports` in `flow-api`'s
   configuration. Without it `POST /v1/exports` answers 503 and
   `/v1/module` does not list the `exports` capability; with it, a tenant
   whose user lacks the grants gets exports that fail and say so.

Files are never deleted by flowsvc: expire them with the bucket's lifecycle
rules. Jobs are kept 30 days.
