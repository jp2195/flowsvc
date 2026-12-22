-- 008: version 8 to 9. export_jobs and saved_queries lose their tenant
-- column: flow-api serves one organization, and every token sees them all.
-- The column led their sorting keys, which an ALTER cannot change, so each
-- table is built again and exchanged for the old one. Its rows are kept.
--
-- Stop flow-api first: a query saved, or an export's state recorded, while
-- this runs may be lost. Each table is safe to do again after a failure: the
-- copy is dropped and made from the one in use, whichever shape that has.

DROP TABLE IF EXISTS flows.export_jobs_new;
CREATE TABLE IF NOT EXISTS flows.export_jobs_new
(
    id           String,
    created_by   LowCardinality(String),
    state        Enum8('queued' = 1, 'running' = 2, 'done' = 3, 'failed' = 4),
    format       Enum8('parquet' = 1, 'csv' = 2),
    range_from   DateTime64(9, 'UTC'),
    range_to     DateTime64(9, 'UTC'),
    filter       String,
    object_key   String,
    rows         UInt64,
    bytes        UInt64,
    error        String,
    created_at   DateTime64(3, 'UTC'),
    started_at   DateTime64(3, 'UTC'),
    finished_at  DateTime64(3, 'UTC'),
    deadline     DateTime64(3, 'UTC'),
    updated_at   DateTime64(9, 'UTC')
)
ENGINE = ReplacingMergeTree(updated_at)
ORDER BY id
TTL toDateTime(created_at) + INTERVAL 30 DAY;
INSERT INTO flows.export_jobs_new SELECT * EXCEPT (tenant) FROM flows.export_jobs;
EXCHANGE TABLES flows.export_jobs AND flows.export_jobs_new;
DROP TABLE flows.export_jobs_new;

DROP TABLE IF EXISTS flows.saved_queries_new;
CREATE TABLE IF NOT EXISTS flows.saved_queries_new
(
    id           String,
    name         String,
    link         String,
    created_by   LowCardinality(String),
    created_at   DateTime64(3, 'UTC'),
    updated_by   LowCardinality(String),
    updated_at   DateTime64(9, 'UTC'),
    deleted      UInt8
)
ENGINE = ReplacingMergeTree(updated_at, deleted)
ORDER BY id;
INSERT INTO flows.saved_queries_new SELECT * EXCEPT (tenant) FROM flows.saved_queries;
EXCHANGE TABLES flows.saved_queries AND flows.saved_queries_new;
DROP TABLE flows.saved_queries_new;

INSERT INTO flows.schema_version (version)
SELECT 9 WHERE (SELECT max(version) FROM flows.schema_version) < 9;
