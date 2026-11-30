-- 001: version 1 to 2. Enrichment: raw's enriched columns, the reference
-- data tables and views, rib_routes, the dictionaries, and ingest_mv
-- recreated to fill the new columns.
--
-- Stop flow-writer first. ingest_mv is dropped and created again, and a
-- block inserted between the two would reach no table: ingest keeps
-- nothing. JetStream holds the batches meanwhile, and flow-writer, built
-- for version 2, refuses to start until this has run. Then apply roles.sql
-- again, for the dictionaries' user and the writer's new grants.
--
-- Every other statement is IF NOT EXISTS, so running this twice changes
-- nothing but re-creating the view.

ALTER TABLE flows.raw
    ADD COLUMN IF NOT EXISTS dst_as_path     Array(UInt32)          AFTER parse_flags,
    ADD COLUMN IF NOT EXISTS dst_communities Array(UInt32)          AFTER dst_as_path,
    ADD COLUMN IF NOT EXISTS src_site        LowCardinality(String) AFTER dst_communities,
    ADD COLUMN IF NOT EXISTS dst_site        LowCardinality(String) AFTER src_site,
    ADD COLUMN IF NOT EXISTS src_role        LowCardinality(String) AFTER dst_site,
    ADD COLUMN IF NOT EXISTS dst_role        LowCardinality(String) AFTER src_role,
    ADD COLUMN IF NOT EXISTS exporter_name   LowCardinality(String) AFTER dst_role,
    ADD COLUMN IF NOT EXISTS exporter_site   LowCardinality(String) AFTER exporter_name;

-- REFERENCE DATA
--
-- Three tables, one shape. Each row says where it came from: source is
-- 'manual' for what an operator entered in flowsvc, or the importer's name.
--
-- An operator's row is edited in place: generation 0, replaced by a newer
-- updated_at, removed by a newer row with deleted = 1.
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
    deleted     UInt8 DEFAULT 0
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
    deleted     UInt8 DEFAULT 0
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
    deleted     UInt8 DEFAULT 0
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
    finished_at DateTime64(3) DEFAULT now64(3)
)
ENGINE = MergeTree
ORDER BY (ref, source, generation);

-- A prefix the dictionary cannot parse would fail its whole load, and with
-- it every insert, so prefixes_current passes only well-formed ones:
-- address/length, the length within the family's. What enters ref_prefixes
-- is validated before it gets there; this is the second line.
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
-- Empty, every AS comes from the exporter or is 0.
CREATE TABLE IF NOT EXISTS flows.rib_routes
(
    prefix      String,
    origin_as   UInt32,
    as_path     Array(UInt32),
    communities Array(UInt32)
)
ENGINE = MergeTree
ORDER BY prefix;

-- DICTIONARIES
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
SOURCE(CLICKHOUSE(USER 'flowsvc_dict' QUERY 'SELECT prefix, site, role FROM flows.prefixes_current'))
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
SOURCE(CLICKHOUSE(USER 'flowsvc_dict' QUERY 'SELECT prefix, origin_as, as_path, communities FROM flows.rib_routes'))
LAYOUT(IP_TRIE)
LIFETIME(MIN 60 MAX 120);

DROP VIEW IF EXISTS flows.ingest_mv;

-- ingest_mv copies each block inserted into ingest to raw, enriching it.
--
-- AS: the exporter's number when it sent one (nonzero), else the RIB's
-- origin for the address, else 0. The destination's path and communities
-- are the RIB's. Sites and roles come from ref_prefixes, the exporter's
-- name and site from ref_devices; unknown is ''.
CREATE MATERIALIZED VIEW flows.ingest_mv TO flows.raw AS
SELECT
    ts, flow_start, flow_end, collector_id, exporter_ip, observation_domain_id, flow_type,
    bytes, packets, sampling_rate, src_addr, dst_addr, src_port, dst_port, proto,
    tcp_flags, ip_tos, icmp_type, icmp_code, in_if, out_if,
    if(i.src_as != 0, i.src_as, dictGetOrDefault('flows.rib_dict', 'origin_as', src_addr, toUInt32(0))) AS src_as,
    if(i.dst_as != 0, i.dst_as, dictGetOrDefault('flows.rib_dict', 'origin_as', dst_addr, toUInt32(0))) AS dst_as,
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

INSERT INTO flows.schema_version (version)
SELECT 2 WHERE (SELECT max(version) FROM flows.schema_version) < 2;
