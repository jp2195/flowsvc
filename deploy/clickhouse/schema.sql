-- flowsvc ClickHouse schema.
--
-- flow-writer inserts every flow into flows.ingest, a Null table that keeps
-- nothing. ingest_mv turns each inserted block into flows.raw rows, enriched
-- at insert time from dictionaries: AS numbers and paths from the RIB, sites
-- and roles from flowsvc's own reference data. rollup_1m and rollup_1h
-- sum raw by minute and by hour, kept far longer than raw.
--
-- Reference data is flowsvc's own. ref_prefixes, ref_devices and
-- ref_interfaces hold what an operator enters and what importers (a file,
-- NetBox, SNMP) bring in; the dictionaries read only these local tables, and
-- the RIB only rib_routes, which an optional feed fills from Vantage. So an
-- importer or Vantage being absent, or down, leaves the last data in place
-- and never stops an insert: a dictionary whose source fails to load makes
-- every dictGet throw, defaults included (measured against 26.8).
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
-- is version 8; it must equal clickhouse.ExpectedSchemaVersion, and
-- TestSchemaVersionMatches fails if either moves alone.
CREATE TABLE IF NOT EXISTS flows.schema_version
(
    version     UInt32,
    applied_at  DateTime DEFAULT now()
)
ENGINE = MergeTree ORDER BY version;

INSERT INTO flows.schema_version (version)
SELECT 8 WHERE (SELECT count() FROM flows.schema_version) = 0;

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
--
-- ttl_only_drop_parts makes expiry drop whole parts instead of rewriting
-- them without their oldest rows, so a day of flows goes at once, when its
-- newest row expires.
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
    parse_flags            Array(LowCardinality(String)),
    -- Enrichment, computed by ingest_mv. src_as and dst_as above are the
    -- exporter's when it sent one and the RIB's otherwise; the path and
    -- communities come from the RIB alone.
    dst_as_path            Array(UInt32),
    dst_communities        Array(UInt32),
    src_site               LowCardinality(String),
    dst_site               LowCardinality(String),
    src_role               LowCardinality(String),
    dst_role               LowCardinality(String),
    exporter_name          LowCardinality(String),
    exporter_site          LowCardinality(String)
)
ENGINE = MergeTree
PARTITION BY toDate(ts)
ORDER BY (toStartOfMinute(ts), exporter_ip, in_if, out_if)
TTL toDateTime(ts) + INTERVAL 14 DAY
SETTINGS non_replicated_deduplication_window = 1000, ttl_only_drop_parts = 1;

-- REFERENCE DATA
--
-- Three tables, one shape. Each row says where it came from: source is
-- 'manual' for what an operator entered in flowsvc, or the importer's name.
--
-- An operator's row is edited in place: generation 0, replaced by a newer
-- updated_at, removed by a newer row with deleted = 1.
--
-- changed_by names who wrote a row, and who ran an import: an API token's
-- name, "flowctl", or a name flowctl's -by gives. '' is unknown (rows
-- written before version 5).
--
-- An importer writes its whole snapshot under a new generation, then
-- records that generation in ref_imports. Until then the rows are invisible,
-- so a run that dies halfway changes nothing; after it, only the newest
-- recorded generation of each source counts, so whatever the source no
-- longer reports drops out. Older generations are deleted by the importer
-- once the new one is recorded.
--
-- The *_current views resolve one row per key: an operator's row wins over
-- any import, and between imports the most recently recorded wins. The
-- dictionaries read those views.
CREATE TABLE IF NOT EXISTS flows.ref_prefixes
(
    prefix      String,
    site        LowCardinality(String),
    role        LowCardinality(String),
    source      LowCardinality(String),
    generation  UInt64,
    updated_at  DateTime64(3) DEFAULT now64(3),
    deleted     UInt8 DEFAULT 0,
    changed_by  LowCardinality(String) DEFAULT '',
    -- address/length, the length within the family's: an insert holding
    -- any other prefix is refused whole (see prefixes_current).
    CONSTRAINT prefix_valid CHECK ifNull(length(splitByChar('/', prefix)) = 2 AND toIPv6OrNull(splitByChar('/', prefix)[1]) IS NOT NULL
        AND toUInt8OrNull(splitByChar('/', prefix)[2]) <= if(position(prefix, ':') > 0, 128, 32), 0)
)
ENGINE = ReplacingMergeTree(updated_at, deleted)
ORDER BY (source, generation, prefix);

CREATE TABLE IF NOT EXISTS flows.ref_devices
(
    exporter_ip IPv6,
    name        LowCardinality(String),
    site        LowCardinality(String),
    role        LowCardinality(String),
    source      LowCardinality(String),
    generation  UInt64,
    updated_at  DateTime64(3) DEFAULT now64(3),
    deleted     UInt8 DEFAULT 0,
    changed_by  LowCardinality(String) DEFAULT ''
)
ENGINE = ReplacingMergeTree(updated_at, deleted)
ORDER BY (source, generation, exporter_ip);

CREATE TABLE IF NOT EXISTS flows.ref_interfaces
(
    exporter_ip IPv6,
    if_index    UInt32,
    name        String,
    description String,
    speed_bps   UInt64,
    source      LowCardinality(String),
    generation  UInt64,
    updated_at  DateTime64(3) DEFAULT now64(3),
    deleted     UInt8 DEFAULT 0,
    changed_by  LowCardinality(String) DEFAULT ''
)
ENGINE = ReplacingMergeTree(updated_at, deleted)
ORDER BY (source, generation, exporter_ip, if_index);

-- ref_imports records each finished import: which table, which source,
-- which generation and how many rows. It is also the import history.
CREATE TABLE IF NOT EXISTS flows.ref_imports
(
    ref         LowCardinality(String),
    source      LowCardinality(String),
    generation  UInt64,
    rows        UInt64,
    finished_at DateTime64(3) DEFAULT now64(3),
    changed_by  LowCardinality(String) DEFAULT ''
)
ENGINE = MergeTree
ORDER BY (ref, source, generation);

-- A prefix the dictionary cannot parse would fail its whole load, and with
-- it every insert (measured), so prefixes_current passes only well-formed
-- ones: address/length, the length within the family's. ref_prefixes'
-- constraint refuses any other at insert; this is the second line.
CREATE VIEW IF NOT EXISTS flows.prefixes_current AS
SELECT prefix, argMin(site, rank) AS site, argMin(role, rank) AS role
FROM
(
    SELECT prefix, site, role, (source != 'manual', -toInt64(generation)) AS rank
    FROM flows.ref_prefixes FINAL
    WHERE (source = 'manual' OR (source, generation) IN
            (SELECT source, max(generation) FROM flows.ref_imports WHERE ref = 'prefixes' GROUP BY source))
      AND length(splitByChar('/', prefix)) = 2
      AND toIPv6OrNull(splitByChar('/', prefix)[1]) IS NOT NULL
      AND toUInt8OrNull(splitByChar('/', prefix)[2]) <= if(position(prefix, ':') > 0, 128, 32)
)
GROUP BY prefix;

CREATE VIEW IF NOT EXISTS flows.devices_current AS
SELECT exporter_ip, argMin(name, rank) AS name, argMin(site, rank) AS site, argMin(role, rank) AS role
FROM
(
    SELECT exporter_ip, name, site, role, (source != 'manual', -toInt64(generation)) AS rank
    FROM flows.ref_devices FINAL
    WHERE source = 'manual' OR (source, generation) IN
            (SELECT source, max(generation) FROM flows.ref_imports WHERE ref = 'devices' GROUP BY source)
)
GROUP BY exporter_ip;

CREATE VIEW IF NOT EXISTS flows.interfaces_current AS
SELECT exporter_ip, if_index, argMin(name, rank) AS name, argMin(description, rank) AS description,
       argMin(speed_bps, rank) AS speed_bps
FROM
(
    SELECT exporter_ip, if_index, name, description, speed_bps, (source != 'manual', -toInt64(generation)) AS rank
    FROM flows.ref_interfaces FINAL
    WHERE source = 'manual' OR (source, generation) IN
            (SELECT source, max(generation) FROM flows.ref_imports WHERE ref = 'interfaces' GROUP BY source)
)
GROUP BY exporter_ip, if_index;

-- rib_routes is the RIB the dictionary reads: one reference router's
-- Loc-RIB, one row per prefix. Nothing in this file fills it;
-- feeds/rib_vantage.sql does, where Vantage runs on the same ClickHouse.
-- Empty, every AS comes from the exporter or is 0. rib_dict reads it
-- directly, so its constraint is the only guard against a prefix that would
-- fail the dictionary's load, and every insert with it.
CREATE TABLE IF NOT EXISTS flows.rib_routes
(
    prefix      String,
    origin_as   UInt32,
    as_path     Array(UInt32),
    communities Array(UInt32),
    CONSTRAINT prefix_valid CHECK ifNull(length(splitByChar('/', prefix)) = 2 AND toIPv6OrNull(splitByChar('/', prefix)[1]) IS NOT NULL
        AND toUInt8OrNull(splitByChar('/', prefix)[2]) <= if(position(prefix, ':') > 0, 128, 32), 0)
)
ENGINE = MergeTree
ORDER BY prefix;

-- DICTIONARIES
--
-- prefixes_dict and rib_dict hold an empty 0.0.0.0/0 unless their source
-- has one. The trie keeps IPv4 as ::ffff:0:0/96, which a default route for
-- IPv6, ::/0, also covers: without the empty one, every IPv4 address no
-- prefix covers would take the IPv6 default's site and AS path.
--
-- Each reads a local table or view as flowsvc_dict, a read-only user with
-- no password that can log in from the server itself and nowhere else
-- (roles.sql creates it): a source query needs a user, and this way no
-- credential is written into the schema. The reference dictionaries reload
-- within a minute of an edit; the RIB follows its feed.
CREATE DICTIONARY IF NOT EXISTS flows.prefixes_dict
(
    prefix String,
    site   String,
    role   String
)
PRIMARY KEY prefix
SOURCE(CLICKHOUSE(USER 'flowsvc_dict' QUERY 'SELECT prefix, site, role FROM flows.prefixes_current UNION ALL SELECT \'0.0.0.0/0\', \'\', \'\' WHERE \'0.0.0.0/0\' NOT IN (SELECT prefix FROM flows.prefixes_current)'))
LAYOUT(IP_TRIE)
LIFETIME(MIN 30 MAX 60);

CREATE DICTIONARY IF NOT EXISTS flows.devices_dict
(
    exporter_ip IPv6,
    name        String,
    site        String,
    role        String
)
PRIMARY KEY exporter_ip
SOURCE(CLICKHOUSE(USER 'flowsvc_dict' QUERY 'SELECT exporter_ip, name, site, role FROM flows.devices_current'))
LAYOUT(COMPLEX_KEY_HASHED)
LIFETIME(MIN 30 MAX 60);

-- interfaces_dict is read at query time only: names and descriptions
-- change, so they are looked up when shown, never stored with a flow.
CREATE DICTIONARY IF NOT EXISTS flows.interfaces_dict
(
    exporter_ip IPv6,
    if_index    UInt32,
    name        String,
    description String,
    speed_bps   UInt64
)
PRIMARY KEY exporter_ip, if_index
SOURCE(CLICKHOUSE(USER 'flowsvc_dict' QUERY 'SELECT exporter_ip, if_index, name, description, speed_bps FROM flows.interfaces_current'))
LAYOUT(COMPLEX_KEY_HASHED)
LIFETIME(MIN 30 MAX 60);

CREATE DICTIONARY IF NOT EXISTS flows.rib_dict
(
    prefix      String,
    origin_as   UInt32,
    as_path     Array(UInt32),
    communities Array(UInt32)
)
PRIMARY KEY prefix
SOURCE(CLICKHOUSE(USER 'flowsvc_dict' QUERY 'SELECT prefix, origin_as, as_path, communities FROM flows.rib_routes UNION ALL SELECT \'0.0.0.0/0\', 0, [], [] WHERE \'0.0.0.0/0\' NOT IN (SELECT prefix FROM flows.rib_routes)'))
LAYOUT(IP_TRIE)
LIFETIME(MIN 60 MAX 120);

-- ingest_mv copies each block inserted into ingest to raw, enriching it.
--
-- AS: the exporter's number when it sent one, else the RIB's origin for the
-- address, else 0. 0 is no number, and neither is 23456 (AS_TRANS), which an
-- exporter with 2-byte AS fields sends for every AS that needs 4. The destination's path and communities
-- are the RIB's. Sites and roles come from ref_prefixes, the exporter's
-- name and site from ref_devices; unknown is ''.
CREATE MATERIALIZED VIEW IF NOT EXISTS flows.ingest_mv TO flows.raw AS
SELECT
    ts, flow_start, flow_end, collector_id, exporter_ip, observation_domain_id, flow_type,
    bytes, packets, sampling_rate, src_addr, dst_addr, src_port, dst_port, proto,
    tcp_flags, ip_tos, icmp_type, icmp_code, in_if, out_if,
    if(i.src_as NOT IN (0, 23456), i.src_as, dictGetOrDefault('flows.rib_dict', 'origin_as', src_addr, toUInt32(0))) AS src_as,
    if(i.dst_as NOT IN (0, 23456), i.dst_as, dictGetOrDefault('flows.rib_dict', 'origin_as', dst_addr, toUInt32(0))) AS dst_as,
    next_hop, bgp_next_hop, src_vlan, dst_vlan, etype, flow_direction,
    forwarding_status, parse_flags,
    dictGetOrDefault('flows.rib_dict', 'as_path', dst_addr, CAST([], 'Array(UInt32)')) AS dst_as_path,
    dictGetOrDefault('flows.rib_dict', 'communities', dst_addr, CAST([], 'Array(UInt32)')) AS dst_communities,
    dictGetOrDefault('flows.prefixes_dict', 'site', src_addr, '') AS src_site,
    dictGetOrDefault('flows.prefixes_dict', 'site', dst_addr, '') AS dst_site,
    dictGetOrDefault('flows.prefixes_dict', 'role', src_addr, '') AS src_role,
    dictGetOrDefault('flows.prefixes_dict', 'role', dst_addr, '') AS dst_role,
    dictGetOrDefault('flows.devices_dict', 'name', tuple(exporter_ip), '') AS exporter_name,
    dictGetOrDefault('flows.devices_dict', 'site', tuple(exporter_ip), '') AS exporter_site
FROM flows.ingest AS i;

-- ROLLUPS
--
-- rollup_1m and rollup_1h hold raw summed by minute and by hour over the
-- dimensions most queries split or filter by: exporter, interfaces, AS
-- numbers, protocol, sites, EtherType, flow direction. Ports and addresses stay in raw
-- alone. How much smaller than raw that makes a rollup depends on how many
-- ASes the traffic spans (docs/measurements.md). bytes and packets are already
-- scaled by the sampling rate; flows counts flow records as exported.
--
-- The views run as whoever applied this file (DEFINER = CURRENT_USER),
-- not as the inserting user: ClickHouse would otherwise require
-- flow-writer to be able to read raw, which it is not granted. Keep that
-- user: dropping it breaks both views until they are recreated.
--
-- Each is filled from raw by its own view as raw is inserted into, so
-- both see every row raw stores and nothing it does not: a retried block
-- raw deduplicates is not counted twice here (TestRetriedInsertIsStoredOnce).
-- A SummingMergeTree sums rows of one key as parts merge; a query still
-- sums (sum(bytes) ... GROUP BY), as a key's rows may not be merged yet.
--
-- Retention: 90 days by the minute, two years by the hour. A deployment
-- that wants others changes them with ALTER TABLE ... MODIFY TTL, and
-- storage/tiered.sql moves rollup_1h to a cold volume after 30 days where
-- one exists. Expiry drops whole parts, so the last hours of a day, and of a
-- month in rollup_1h, keep the rest of it until they expire too.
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
    flow_direction UInt8,
    bytes        UInt64 CODEC(ZSTD(1)),
    packets      UInt64 CODEC(ZSTD(1)),
    flows        UInt64 CODEC(ZSTD(1))
)
ENGINE = SummingMergeTree((bytes, packets, flows))
PARTITION BY toDate(ts)
PRIMARY KEY (ts, exporter_ip, in_if, out_if, src_as, dst_as, proto, src_site, dst_site, etype)
ORDER BY (ts, exporter_ip, in_if, out_if, src_as, dst_as, proto, src_site, dst_site, etype, flow_direction)
TTL ts + INTERVAL 90 DAY
SETTINGS non_replicated_deduplication_window = 1000, ttl_only_drop_parts = 1;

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
    flow_direction UInt8,
    bytes        UInt64 CODEC(ZSTD(1)),
    packets      UInt64 CODEC(ZSTD(1)),
    flows        UInt64 CODEC(ZSTD(1))
)
ENGINE = SummingMergeTree((bytes, packets, flows))
PARTITION BY toYYYYMM(ts)
PRIMARY KEY (ts, exporter_ip, in_if, out_if, src_as, dst_as, proto, src_site, dst_site, etype)
ORDER BY (ts, exporter_ip, in_if, out_if, src_as, dst_as, proto, src_site, dst_site, etype, flow_direction)
TTL ts + INTERVAL 2 YEAR
SETTINGS non_replicated_deduplication_window = 1000, ttl_only_drop_parts = 1;

CREATE MATERIALIZED VIEW IF NOT EXISTS flows.rollup_1m_mv TO flows.rollup_1m
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT toStartOfMinute(ts) AS ts, exporter_ip, in_if, out_if, src_as, dst_as, proto, src_site, dst_site, etype, flow_direction,
       sum(bytes) AS bytes, sum(packets) AS packets, count() AS flows
FROM flows.raw
GROUP BY ts, exporter_ip, in_if, out_if, src_as, dst_as, proto, src_site, dst_site, etype, flow_direction;

CREATE MATERIALIZED VIEW IF NOT EXISTS flows.rollup_1h_mv TO flows.rollup_1h
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT toStartOfHour(ts) AS ts, exporter_ip, in_if, out_if, src_as, dst_as, proto, src_site, dst_site, etype, flow_direction,
       sum(bytes) AS bytes, sum(packets) AS packets, count() AS flows
FROM flows.raw
GROUP BY ts, exporter_ip, in_if, out_if, src_as, dst_as, proto, src_site, dst_site, etype, flow_direction;

-- COUNTING A FLOW ONCE
--
-- An exporter that meters flows both where they enter and where they leave
-- reports most of them twice: once with flow_direction 0 (ingress), once
-- with 1 (egress). Adding up both doubles the traffic. Leaving out every
-- egress flow is no better: a router often meters both directions on its
-- WAN interface alone, and there each flow is reported once.
--
-- What tells them apart is where the flow came in. An egress flow is a
-- second report exactly when its input interface is metered on ingress.
-- ingress_metered lists those interfaces by UTC day, for exporters that
-- report egress flows at all (for any other it has nothing to say, and
-- stays small). Any total over raw or a rollup leaves out the second
-- reports with
--
--   AND (flow_direction != 1 OR (toDate(ts, 'UTC'), exporter_ip, in_if) NOT IN
--        (SELECT day, exporter_ip, in_if FROM flows.ingress_metered WHERE day BETWEEN ... AND ...))
--
-- which flow-api and the Grafana dashboards do. An interface index of 0 is
-- never listed: it is what a flow the router itself sent carries, and that
-- one is only ever reported on egress.
CREATE VIEW IF NOT EXISTS flows.ingress_metered AS
SELECT day, exporter_ip, arrayJoin(interfaces) AS in_if
FROM
(
    SELECT toDate(ts, 'UTC') AS day, exporter_ip,
           groupUniqArrayIf(in_if, flow_direction != 1 AND in_if != 0) AS interfaces
    FROM flows.rollup_1h
    GROUP BY day, exporter_ip
    HAVING countIf(flow_direction = 1) > 0
);

-- EXPORTS
--
-- export_jobs records each export of raw flows to object storage that
-- flow-api runs: one row per state a job passes through (queued, running,
-- then done or failed), each a whole copy of the job, so the newest
-- updated_at is the job. flow-api writes it through its reference
-- connection (flow_ref); a tenant's own user never reads it. The file
-- itself is written by ClickHouse, as the tenant's user, to a named
-- collection flow-api refers to by name (docs/exports.md).
--
-- deadline is when the job must be over. A job still queued or running a
-- minute past it was left behind by a flow-api that stopped, and reads as
-- failed. started_at and finished_at are 0 until the job gets there. Jobs
-- are kept 30 days; the files are the bucket's to expire.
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

-- SAVED QUERIES
--
-- saved_queries keeps each tenant's saved views of the flow UI: a name and
-- the link that opens the view, a path under /flows/ and its query string.
-- Every change is a whole new row, so the newest updated_at is the query;
-- deleting one writes a row with deleted = 1, which FINAL drops. flow-api
-- writes it through its reference connection (flow_ref), the same as
-- export_jobs; a tenant's own user never reads it.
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
