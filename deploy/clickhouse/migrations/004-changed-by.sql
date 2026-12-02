-- 004: version 4 to 5. Reference data records who made each change:
-- changed_by on every row (the API token's name, "flowctl", or whoever
-- flowctl's -by names) and on each recorded import. Rows written before
-- this have '', unknown.
ALTER TABLE flows.ref_prefixes ADD COLUMN IF NOT EXISTS changed_by LowCardinality(String) DEFAULT '' AFTER deleted;
ALTER TABLE flows.ref_devices ADD COLUMN IF NOT EXISTS changed_by LowCardinality(String) DEFAULT '' AFTER deleted;
ALTER TABLE flows.ref_interfaces ADD COLUMN IF NOT EXISTS changed_by LowCardinality(String) DEFAULT '' AFTER deleted;
ALTER TABLE flows.ref_imports ADD COLUMN IF NOT EXISTS changed_by LowCardinality(String) DEFAULT '' AFTER finished_at;

INSERT INTO flows.schema_version (version)
SELECT 5 WHERE (SELECT max(version) FROM flows.schema_version) < 5;
