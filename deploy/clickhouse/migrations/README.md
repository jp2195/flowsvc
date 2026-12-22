# Migrations

One file per schema version step, named `NNN-description.sql` and applied in
lexical order after `schema.sql`: `001-...` moves version 1 to 2. Each ends
with a conditional version row,

```sql
INSERT INTO flows.schema_version (version)
SELECT N WHERE (SELECT max(version) FROM flows.schema_version) < N;
```

so applying it twice, or to a database the current `schema.sql` created,
changes nothing.

`flowctl schema apply` runs the ones a database lacks, then `roles.sql`, which
grants what the new objects need. By hand, stop flow-writer first: a migration
may recreate `ingest_mv`, and a block inserted in between is lost.

| File | Version | What |
|---|---|---|
| `001-enrichment.sql` | 1 to 2 | enriched columns, reference data, dictionaries |
| `002-prefix-constraints.sql` | 2 to 3 | ref_prefixes and rib_routes refuse malformed prefixes |
| `003-rollups.sql` | 3 to 4 | rollup_1m and rollup_1h |
| `004-changed-by.sql` | 4 to 5 | reference data records who changed each row and ran each import |
| `005-export-jobs.sql` | 5 to 6 | export_jobs, the state of each export of raw flows |
| `006-saved-queries.sql` | 6 to 7 | saved_queries, each tenant's saved views of the flow UI |
| `007-flow-direction.sql` | 7 to 8 | the rollups keep flow_direction, and ingress_metered tells which flows are reported twice |
| `008-one-organization.sql` | 8 to 9 | export_jobs and saved_queries lose their tenant column |
