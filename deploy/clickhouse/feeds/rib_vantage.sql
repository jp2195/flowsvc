-- rib_vantage.sql: the RIB feed from Vantage. Optional; apply it after
-- schema.sql only where Vantage writes to this same ClickHouse.
--
-- Every 60 s rib_feed replaces rib_routes, whole and atomically, with one
-- reference router's Loc-RIB as Vantage holds it now: the router's current
-- BMP session (the newest per collector), routes not withdrawn, the newest
-- version of each, one row per prefix. The origin AS is the path's last;
-- a locally originated route, with an empty path, gives 0.
--
-- The reference router is the lowest address with a Loc-RIB. To choose
-- another, replace the ref CTE's query with SELECT toIPv6('<address>') AS ip
-- and apply this file again after DROP VIEW flows.rib_feed. Only one: the
-- dictionary is keyed by prefix alone, so it can hold one view of routing.
--
-- If Vantage's table goes away or a refresh fails, rib_routes keeps what the
-- last good refresh wrote and ingest carries on; system.view_refreshes shows
-- the error. Prefixes the dictionary could not parse are left out here, so
-- one cannot hold up the rest (rib_routes would refuse the whole refresh).
--
-- The refresh runs with the rights of whoever applies this file, who needs
-- SELECT on vantage.route_unicast_current and INSERT on flows.rib_routes.
CREATE MATERIALIZED VIEW IF NOT EXISTS flows.rib_feed
REFRESH EVERY 60 SECOND
TO flows.rib_routes
AS
WITH
    ref AS
    (
        SELECT min(router_ip) AS ip FROM vantage.route_unicast_current WHERE rib = 'loc_rib'
    ),
    cur AS
    (
        SELECT collector_id, router_ip, max(session_id) AS sid
        FROM vantage.route_unicast_current
        WHERE rib = 'loc_rib' AND router_ip = (SELECT ip FROM ref)
        GROUP BY collector_id, router_ip
    )
SELECT prefix, if(empty(path), toUInt32(0), path[-1]) AS origin_as, path AS as_path, comms AS communities
FROM
(
    SELECT prefix, argMax(as_path, seq) AS path, argMax(communities, seq) AS comms
    FROM vantage.route_unicast_current FINAL
    WHERE rib = 'loc_rib' AND is_withdraw = 0
      AND (collector_id, router_ip, session_id) IN (SELECT collector_id, router_ip, sid FROM cur)
      AND ifNull(length(splitByChar('/', prefix)) = 2 AND toIPv6OrNull(splitByChar('/', prefix)[1]) IS NOT NULL
          AND toUInt8OrNull(splitByChar('/', prefix)[2]) <= if(position(prefix, ':') > 0, 128, 32), 0)
    GROUP BY prefix
);
