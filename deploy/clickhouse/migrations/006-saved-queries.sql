-- 006: version 6 to 7. saved_queries, each tenant's saved views of the
-- flow UI (see schema.sql). Apply roles.sql again afterwards: it grants
-- flow_ref the table.
CREATE TABLE IF NOT EXISTS flows.saved_queries
(
    tenant       LowCardinality(String),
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
ORDER BY (tenant, id);

INSERT INTO flows.schema_version (version)
SELECT 7 WHERE (SELECT max(version) FROM flows.schema_version) < 7;
