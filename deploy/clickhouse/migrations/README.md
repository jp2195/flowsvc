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

There are none yet: `schema.sql` is version 1.
