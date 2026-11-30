-- 002: version 2 to 3. ref_prefixes and rib_routes refuse a prefix the
-- dictionaries could not parse, at insert, instead of the dictionary
-- failing its load and every flow insert with it. Rows already there are
-- not checked: prefixes_current filters ref_prefixes, and rib_routes is
-- refilled whole by its feed.

ALTER TABLE flows.ref_prefixes ADD CONSTRAINT IF NOT EXISTS prefix_valid CHECK ifNull(length(splitByChar('/', prefix)) = 2 AND toIPv6OrNull(splitByChar('/', prefix)[1]) IS NOT NULL
        AND toUInt8OrNull(splitByChar('/', prefix)[2]) <= if(position(prefix, ':') > 0, 128, 32), 0);

ALTER TABLE flows.rib_routes ADD CONSTRAINT IF NOT EXISTS prefix_valid CHECK ifNull(length(splitByChar('/', prefix)) = 2 AND toIPv6OrNull(splitByChar('/', prefix)[1]) IS NOT NULL
        AND toUInt8OrNull(splitByChar('/', prefix)[2]) <= if(position(prefix, ':') > 0, 128, 32), 0);

INSERT INTO flows.schema_version (version)
SELECT 3 WHERE (SELECT max(version) FROM flows.schema_version) < 3;
