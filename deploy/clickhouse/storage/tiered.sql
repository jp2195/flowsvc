-- tiered.sql: keep recent hourly rollups on fast local disk and move them to
-- a cheaper cold volume (S3, say) after 30 days. Optional; apply it after
-- schema.sql where the server has the storage policy flowsvc_tiered, with
-- a volume named default on the default disk, the hot one, and one named
-- cold (storage.example.xml is one). Without that policy these statements
-- fail, and nothing else depends on them.
--
-- The hot volume is named default because ClickHouse moves a table to a new
-- policy only if it holds the old policy's volumes by name, and the
-- default policy's one volume is called default (measured on 26.8).

ALTER TABLE flows.rollup_1h MODIFY SETTING storage_policy = 'flowsvc_tiered';

ALTER TABLE flows.rollup_1h MODIFY TTL ts + INTERVAL 30 DAY TO VOLUME 'cold', ts + INTERVAL 2 YEAR;
