-- 005: version 5 to 6. export_jobs, the state of each export of raw flows
-- to object storage (see schema.sql). Apply roles.sql again afterwards: it
-- grants flow_ref the table and creates the flow_export role.
CREATE TABLE IF NOT EXISTS flows.export_jobs
(
    tenant       LowCardinality(String),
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
ORDER BY (tenant, id)
TTL toDateTime(created_at) + INTERVAL 30 DAY;

INSERT INTO flows.schema_version (version)
SELECT 6 WHERE (SELECT max(version) FROM flows.schema_version) < 6;
