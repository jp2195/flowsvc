-- 007: version 7 to 8. The rollups keep each flow's direction, so a flow an
-- exporter reports both entering and leaving is counted once (see COUNTING A
-- FLOW ONCE in schema.sql); AS 23456 is read as no AS number; an IPv6 default
-- route no longer covers IPv4 addresses; and expiry drops whole parts.
--
-- Rows rolled up before this have flow_direction 0, whatever it was: totals
-- over them stay as they were. For the rest of the UTC day this runs in, an
-- exporter that reports egress flows only, on interfaces it used before, has
-- those flows left out of totals; from the next day it is counted in full.
-- Run it just before midnight UTC to avoid that.
--
-- Stop flow-writer first, and apply roles.sql again after.

ALTER TABLE flows.rollup_1m ADD COLUMN IF NOT EXISTS flow_direction UInt8 AFTER etype,
    MODIFY ORDER BY (ts, exporter_ip, in_if, out_if, src_as, dst_as, proto, src_site, dst_site, etype, flow_direction);
ALTER TABLE flows.rollup_1h ADD COLUMN IF NOT EXISTS flow_direction UInt8 AFTER etype,
    MODIFY ORDER BY (ts, exporter_ip, in_if, out_if, src_as, dst_as, proto, src_site, dst_site, etype, flow_direction);
ALTER TABLE flows.raw MODIFY SETTING ttl_only_drop_parts = 1;
ALTER TABLE flows.rollup_1m MODIFY SETTING ttl_only_drop_parts = 1;
ALTER TABLE flows.rollup_1h MODIFY SETTING ttl_only_drop_parts = 1;

DROP VIEW IF EXISTS flows.rollup_1m_mv;
CREATE MATERIALIZED VIEW IF NOT EXISTS flows.rollup_1m_mv TO flows.rollup_1m
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT toStartOfMinute(ts) AS ts, exporter_ip, in_if, out_if, src_as, dst_as, proto, src_site, dst_site, etype, flow_direction,
       sum(bytes) AS bytes, sum(packets) AS packets, count() AS flows
FROM flows.raw
GROUP BY ts, exporter_ip, in_if, out_if, src_as, dst_as, proto, src_site, dst_site, etype, flow_direction;

DROP VIEW IF EXISTS flows.rollup_1h_mv;
CREATE MATERIALIZED VIEW IF NOT EXISTS flows.rollup_1h_mv TO flows.rollup_1h
DEFINER = CURRENT_USER SQL SECURITY DEFINER AS
SELECT toStartOfHour(ts) AS ts, exporter_ip, in_if, out_if, src_as, dst_as, proto, src_site, dst_site, etype, flow_direction,
       sum(bytes) AS bytes, sum(packets) AS packets, count() AS flows
FROM flows.raw
GROUP BY ts, exporter_ip, in_if, out_if, src_as, dst_as, proto, src_site, dst_site, etype, flow_direction;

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

CREATE OR REPLACE DICTIONARY flows.prefixes_dict
(
    prefix String,
    site   String,
    role   String
)
PRIMARY KEY prefix
SOURCE(CLICKHOUSE(USER 'flowsvc_dict' QUERY 'SELECT prefix, site, role FROM flows.prefixes_current UNION ALL SELECT \'0.0.0.0/0\', \'\', \'\' WHERE \'0.0.0.0/0\' NOT IN (SELECT prefix FROM flows.prefixes_current)'))
LAYOUT(IP_TRIE)
LIFETIME(MIN 30 MAX 60);

CREATE OR REPLACE DICTIONARY flows.rib_dict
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

DROP VIEW IF EXISTS flows.ingest_mv;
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

INSERT INTO flows.schema_version (version)
SELECT 8 WHERE (SELECT max(version) FROM flows.schema_version) < 8;
