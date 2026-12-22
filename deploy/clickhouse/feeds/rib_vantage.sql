-- rib_vantage.sql: the RIB feed from Vantage. Optional; apply it after
-- schema.sql only where Vantage writes to this same ClickHouse, with a schema
-- that has vantage.route_unicast_state (version 3 and later).
--
-- Every 60 s rib_feed replaces rib_routes, whole and atomically, with one
-- router's Loc-RIB as one Vantage collector sees it now, one row per prefix
-- of the global table. The origin AS is the path's last; a locally
-- originated route, with an empty path, gives 0.
--
-- Only one view of routing, because the dictionary is keyed by prefix alone,
-- and one collector's, because two that watch the same router do not see each
-- change at the same moment. It is the lowest router address, then the
-- lowest collector ID, among those that
--
--   - hold a Loc-RIB whose BGP session is up, on a collector heard from in
--     the last ten minutes, and
--   - have at least nine tenths of the routes the fullest one has, which
--     passes over a branch router, and a router still sending its table after
--     a reconnect.
--
-- To name the reference router instead, add AND router_ip =
-- toIPv6('<address>') to the views CTE and apply this file again after DROP
-- VIEW flows.rib_feed.
--
-- With no such Loc-RIB, or Vantage's view gone, or any other failure, the
-- refresh fails and rib_routes keeps what the last good one wrote:
-- system.view_refreshes shows the error, and ingest carries on. Prefixes the
-- dictionary could not parse are left out here, so one cannot hold up the
-- rest (rib_routes would refuse the whole refresh).
--
-- The refresh runs with the rights of whoever applies this file, who needs
-- SELECT on vantage.route_unicast_state and the tables it reads, and INSERT
-- on flows.rib_routes.
CREATE MATERIALIZED VIEW IF NOT EXISTS flows.rib_feed
REFRESH EVERY 60 SECOND
TO flows.rib_routes
AS
WITH
    views AS
    (
        SELECT collector_id, router_ip, count() AS routes
        FROM vantage.route_unicast_state
        WHERE rib = 'loc_rib' AND peer_rd = '' AND is_live = 1 AND last_beat > now() - INTERVAL 10 MINUTE
        GROUP BY collector_id, router_ip
    ),
    ref AS
    (
        SELECT min((router_ip, collector_id)) AS id,
               throwIf(count() = 0, 'Vantage has no live Loc-RIB: rib_routes is left as it is') AS none
        FROM views
        WHERE routes >= 0.9 * (SELECT max(routes) FROM views)
    )
SELECT prefix, if(empty(as_path), toUInt32(0), as_path[-1]) AS origin_as, as_path, communities
FROM vantage.route_unicast_state
WHERE rib = 'loc_rib' AND peer_rd = '' AND is_live = 1
  AND (router_ip, collector_id) = (SELECT id FROM ref WHERE none = 0)
  AND ifNull(length(splitByChar('/', prefix)) = 2 AND toIPv6OrNull(splitByChar('/', prefix)[1]) IS NOT NULL
      AND toUInt8OrNull(splitByChar('/', prefix)[2]) <= if(position(prefix, ':') > 0, 128, 32), 0)
-- A router may hold several paths to a prefix; the newest is the one shown.
ORDER BY seq DESC, path_id
LIMIT 1 BY prefix;
