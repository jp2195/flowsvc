-- 003: version 3 to 4. rollup_1m and rollup_1h, and the views that fill
-- them from raw. They start empty: the views see only rows inserted after
-- this. To fill them from what raw still holds, with flow-writer stopped,
-- before starting it again:
--
--   INSERT INTO flows.rollup_1m SELECT toStartOfMinute(ts) AS ts, exporter_ip, in_if, out_if, src_as, dst_as,
--       proto, src_site, dst_site, etype, sum(bytes), sum(packets), count() FROM flows.raw GROUP BY ALL;
--   (and the same with toStartOfHour into flows.rollup_1h)
--
-- Run that once only: a second run counts everything twice.
CREATE TABLE IF NOT EXISTS flows.rollup_1m
(
    ts           DateTime CODEC(DoubleDelta, ZSTD(1)),
    exporter_ip  IPv6,
    in_if        UInt32,
    out_if       UInt32,
    src_as       UInt32,
    dst_as       UInt32,
    proto        UInt8,
    src_site     LowCardinality(String),
    dst_site     LowCardinality(String),
    etype        UInt16,
    bytes        UInt64 CODEC(ZSTD(1)),
    packets      UInt64 CODEC(ZSTD(1)),
    flows        UInt64 CODEC(ZSTD(1))
)
ENGINE = SummingMergeTree((bytes, packets, flows))
PARTITION BY toDate(ts)
ORDER BY (ts, exporter_ip, in_if, out_if, src_as, dst_as, proto, src_site, dst_site, etype)
TTL ts + INTERVAL 90 DAY
SETTINGS non_replicated_deduplication_window = 1000;

CREATE TABLE IF NOT EXISTS flows.rollup_1h
(
    ts           DateTime CODEC(DoubleDelta, ZSTD(1)),
    exporter_ip  IPv6,
    in_if        UInt32,
    out_if       UInt32,
    src_as       UInt32,
    dst_as       UInt32,
    proto        UInt8,
    src_site     LowCardinality(String),
    dst_site     LowCardinality(String),
    etype        UInt16,
    bytes        UInt64 CODEC(ZSTD(1)),
    packets      UInt64 CODEC(ZSTD(1)),
    flows        UInt64 CODEC(ZSTD(1))
)
ENGINE = SummingMergeTree((bytes, packets, flows))
PARTITION BY toYYYYMM(ts)
ORDER BY (ts, exporter_ip, in_if, out_if, src_as, dst_as, proto, src_site, dst_site, etype)
TTL ts + INTERVAL 2 YEAR
SETTINGS non_replicated_deduplication_window = 1000;

CREATE MATERIALIZED VIEW IF NOT EXISTS flows.rollup_1m_mv TO flows.rollup_1m
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT toStartOfMinute(ts) AS ts, exporter_ip, in_if, out_if, src_as, dst_as, proto, src_site, dst_site, etype,
       sum(bytes) AS bytes, sum(packets) AS packets, count() AS flows
FROM flows.raw
GROUP BY ts, exporter_ip, in_if, out_if, src_as, dst_as, proto, src_site, dst_site, etype;

CREATE MATERIALIZED VIEW IF NOT EXISTS flows.rollup_1h_mv TO flows.rollup_1h
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT toStartOfHour(ts) AS ts, exporter_ip, in_if, out_if, src_as, dst_as, proto, src_site, dst_site, etype,
       sum(bytes) AS bytes, sum(packets) AS packets, count() AS flows
FROM flows.raw
GROUP BY ts, exporter_ip, in_if, out_if, src_as, dst_as, proto, src_site, dst_site, etype;

INSERT INTO flows.schema_version (version)
SELECT 4 WHERE (SELECT max(version) FROM flows.schema_version) < 4;
