-- flowsvc ClickHouse schema.
--
-- flow-writer inserts every flow into flows.ingest, a Null table that keeps
-- nothing. ingest_mv turns each inserted block into flows.raw rows, which is
-- where enrichment from dictionaries will happen at insert time; for now it
-- copies the columns through unchanged. Rollup views will read from
-- flows.raw.
--
-- Times. ts is time_received_ns, the collector's clock, and PARTITION BY,
-- ORDER BY and TTL are keyed on it and never on flow_start or flow_end: those
-- come from the exporter's clock, which can be wrong by hours or years, and a
-- wrong one keyed into the partition would spray rows across partitions or
-- land them past the TTL. flow_start and flow_end stay as data.
--
-- Addresses are IPv6: an IPv4 address is stored IPv4-mapped, as flow.v1
-- carries it, and an absent one is ::.
--
-- This file CREATES; it never MIGRATES. Every statement is IF NOT EXISTS,
-- and the version row is inserted only into a database that has none: a
-- version row claims the tables are this shape, and applying this file to a
-- database an older shape built does not make that true. Moving an existing
-- database forward is the job of deploy/clickhouse/migrations/, one file per
-- version step, applied in lexical order after this file.

CREATE DATABASE IF NOT EXISTS flows;

-- schema_version lets flow-writer refuse to start against a shape it does
-- not expect, rather than insert into the wrong columns quietly. This file
-- is version 1; it must equal clickhouse.ExpectedSchemaVersion, and
-- TestSchemaVersionMatches fails if either moves alone.
CREATE TABLE IF NOT EXISTS flows.schema_version
(
    version     UInt32,
    applied_at  DateTime DEFAULT now()
)
ENGINE = MergeTree ORDER BY version;

INSERT INTO flows.schema_version (version)
SELECT 1 WHERE (SELECT count() FROM flows.schema_version) = 0;

-- ingest is the one table flow-writer writes. Its columns are flow.v1's, one
-- for one, plus the batch fields every record of a batch shares.
CREATE TABLE IF NOT EXISTS flows.ingest
(
    ts                     DateTime64(9),
    flow_start             DateTime64(9),
    flow_end               DateTime64(9),
    collector_id           LowCardinality(String),
    exporter_ip            IPv6,
    observation_domain_id  UInt32,
    flow_type              Enum8('unspecified' = 0, 'netflow_v5' = 1, 'netflow_v9' = 2, 'ipfix' = 3, 'sflow_v5' = 4),
    bytes                  UInt64,
    packets                UInt64,
    sampling_rate          UInt32,
    src_addr               IPv6,
    dst_addr               IPv6,
    src_port               UInt16,
    dst_port               UInt16,
    proto                  UInt8,
    tcp_flags              UInt16,
    ip_tos                 UInt8,
    icmp_type              UInt8,
    icmp_code              UInt8,
    in_if                  UInt32,
    out_if                 UInt32,
    src_as                 UInt32,
    dst_as                 UInt32,
    next_hop               IPv6,
    bgp_next_hop           IPv6,
    src_vlan               UInt16,
    dst_vlan               UInt16,
    etype                  UInt16,
    flow_direction         UInt8,
    forwarding_status      UInt8,
    parse_flags            Array(LowCardinality(String))
)
ENGINE = Null;

-- raw keeps every flow for 14 days. The sort key leads with the minute, then
-- the exporter and its interfaces, which is how flows are almost always
-- filtered; ports and addresses are left out of it to keep it short.
--
-- The 14 days is a default. A deployment that wants another retention sets
-- it once with ALTER TABLE flows.raw MODIFY TTL; this file never changes an
-- existing table.
--
-- non_replicated_deduplication_window makes a retried insert safe. The
-- writer retries a failed block whole, with the same
-- insert_deduplication_token, and ClickHouse then stores the block in raw
-- once. Without the window a non-replicated MergeTree keeps no insert
-- history and stores it twice (measured against 26.8). The writer also sets
-- deduplicate_blocks_in_dependent_materialized_views, which is what carries
-- the token through ingest_mv to raw; it defaults to 1 on 26.8, and is set
-- explicitly so a server profile cannot turn it off. 1000 blocks is about a
-- quarter of an hour of inserts at one a second. A ReplicatedMergeTree
-- deduplicates by default.
CREATE TABLE IF NOT EXISTS flows.raw
(
    ts                     DateTime64(9) CODEC(DoubleDelta, ZSTD(1)),
    flow_start             DateTime64(9) CODEC(DoubleDelta, ZSTD(1)),
    flow_end               DateTime64(9) CODEC(DoubleDelta, ZSTD(1)),
    collector_id           LowCardinality(String),
    exporter_ip            IPv6,
    observation_domain_id  UInt32,
    flow_type              Enum8('unspecified' = 0, 'netflow_v5' = 1, 'netflow_v9' = 2, 'ipfix' = 3, 'sflow_v5' = 4),
    bytes                  UInt64 CODEC(ZSTD(1)),
    packets                UInt64 CODEC(ZSTD(1)),
    sampling_rate          UInt32,
    src_addr               IPv6 CODEC(ZSTD(1)),
    dst_addr               IPv6 CODEC(ZSTD(1)),
    src_port               UInt16,
    dst_port               UInt16,
    proto                  UInt8,
    tcp_flags              UInt16,
    ip_tos                 UInt8,
    icmp_type              UInt8,
    icmp_code              UInt8,
    in_if                  UInt32,
    out_if                 UInt32,
    src_as                 UInt32,
    dst_as                 UInt32,
    next_hop               IPv6 CODEC(ZSTD(1)),
    bgp_next_hop           IPv6 CODEC(ZSTD(1)),
    src_vlan               UInt16,
    dst_vlan               UInt16,
    etype                  UInt16,
    flow_direction         UInt8,
    forwarding_status      UInt8,
    parse_flags            Array(LowCardinality(String))
)
ENGINE = MergeTree
PARTITION BY toDate(ts)
ORDER BY (toStartOfMinute(ts), exporter_ip, in_if, out_if)
TTL toDateTime(ts) + INTERVAL 14 DAY
SETTINGS non_replicated_deduplication_window = 1000;

-- ingest_mv copies each block inserted into ingest to raw. Enrichment
-- (AS from the RIB, sites and roles from NetBox) will be computed here.
CREATE MATERIALIZED VIEW IF NOT EXISTS flows.ingest_mv TO flows.raw AS
SELECT
    ts, flow_start, flow_end, collector_id, exporter_ip, observation_domain_id, flow_type,
    bytes, packets, sampling_rate, src_addr, dst_addr, src_port, dst_port, proto,
    tcp_flags, ip_tos, icmp_type, icmp_code, in_if, out_if, src_as, dst_as,
    next_hop, bgp_next_hop, src_vlan, dst_vlan, etype, flow_direction,
    forwarding_status, parse_flags
FROM flows.ingest;
