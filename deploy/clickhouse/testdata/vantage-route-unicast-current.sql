-- A stand-in for Vantage's vantage.route_unicast_current, for the RIB feed's
-- tests: the columns the feed reads, typed and keyed as in Vantage's
-- deploy/clickhouse/schema.sql. A change there that this does not follow
-- is a change the feed must be checked against.
CREATE TABLE vantage.route_unicast_current
(
    collector_id      LowCardinality(String),
    router_ip         IPv6,
    peer_ip           IPv6,
    rib               Enum8('in_pre' = 0, 'in_post' = 1, 'out_pre' = 2, 'out_post' = 3, 'loc_rib' = 4),
    session_id        UInt64,
    seq               UInt64,
    family            LowCardinality(String),
    prefix            String,
    path_id           UInt32,
    is_withdraw       UInt8,
    as_path           Array(UInt32),
    communities       Array(UInt32)
)
ENGINE = ReplacingMergeTree(seq)
PARTITION BY tuple()
ORDER BY (collector_id, router_ip, session_id, peer_ip, rib, family, prefix, path_id);
