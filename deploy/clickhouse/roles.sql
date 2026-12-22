-- Roles for the users flowsvc connects as. Apply after schema.sql, as a
-- user with access management. Users and their passwords belong to the
-- deployment, not to this repository: create them there and grant them
-- these roles, for example
--
--   CREATE USER flowsvc_writer IDENTIFIED BY '...';
--   GRANT flow_writer TO flowsvc_writer;
--   SET DEFAULT ROLE flow_writer TO flowsvc_writer;
--
-- Never name a user after a role. Where a user and a role share a name,
-- GRANT ... TO that name goes to the user, so re-applying this file would
-- grant the user directly and leave the role, and every other user holding
-- it, without the new privileges.

-- flow_writer may insert into flows.ingest and read the schema version.
--
-- An insert into ingest runs ingest_mv, and ClickHouse checks that the
-- inserting user may SELECT the columns the view reads from ingest. ingest
-- is a Null table that never holds a row, so that grant exposes nothing.
-- The view writes flows.raw with its definer's rights: the writer has no
-- grant on raw and can neither read nor write it directly
-- (TestWriterRoleInsertsOnlyIntoIngest).
CREATE ROLE IF NOT EXISTS flow_writer;
GRANT INSERT, SELECT ON flows.ingest TO flow_writer;
GRANT SELECT ON flows.schema_version TO flow_writer;
-- The lookups ingest_mv makes are checked against the inserting user, so
-- the writer may read the three dictionaries the view uses (and only
-- those: interfaces_dict is for queries).
GRANT dictGet ON flows.rib_dict TO flow_writer;
GRANT dictGet ON flows.prefixes_dict TO flow_writer;
GRANT dictGet ON flows.devices_dict TO flow_writer;

-- flow_read reads flows: raw, the rollups with ingress_metered, and the
-- dictionaries a query looks names up in, plus schema_version, which
-- flow-api checks at startup. flow-api, Grafana's datasource and other
-- read-only consumers hold it; it can change nothing.
CREATE ROLE IF NOT EXISTS flow_read;
GRANT SELECT ON flows.schema_version TO flow_read;
GRANT SELECT ON flows.raw TO flow_read;
GRANT SELECT ON flows.rollup_1m TO flow_read;
GRANT SELECT ON flows.rollup_1h TO flow_read;
GRANT SELECT ON flows.ingress_metered TO flow_read;
GRANT dictGet ON flows.interfaces_dict TO flow_read;
GRANT dictGet ON flows.devices_dict TO flow_read;
GRANT dictGet ON flows.prefixes_dict TO flow_read;
GRANT dictGet ON flows.rib_dict TO flow_read;

-- flow_ref edits the reference data: an operator's rows (flowctl ref, and
-- later the API) and importers' snapshots. It reads and inserts the three
-- tables and records imports; ALTER DELETE is for the lightweight DELETE an
-- import uses to drop its source's older snapshots.
CREATE ROLE IF NOT EXISTS flow_ref;
GRANT SELECT ON flows.schema_version TO flow_ref;
GRANT SELECT, INSERT, ALTER DELETE ON flows.ref_prefixes TO flow_ref;
GRANT SELECT, INSERT, ALTER DELETE ON flows.ref_devices TO flow_ref;
GRANT SELECT, INSERT, ALTER DELETE ON flows.ref_interfaces TO flow_ref;
GRANT SELECT, INSERT ON flows.ref_imports TO flow_ref;
-- flow-api's reference connection also records export jobs: their state is
-- flow-api's own bookkeeping, written whatever the tenant, and kept out of
-- reach of tenants' users, which read flows and nothing else.
GRANT SELECT, INSERT ON flows.export_jobs TO flow_ref;
-- And it keeps tenants' saved queries, for the same reason.
GRANT SELECT, INSERT ON flows.saved_queries TO flow_ref;

-- flow_export lets a tenant's user write an export's file: flow-api runs
-- INSERT INTO FUNCTION s3(<named collection>, ...) SELECT ... FROM raw as
-- the tenant's user, so the tenant's profile and quota bound the export as
-- they bound its queries. A table function needs CREATE TEMPORARY TABLE.
-- The rest of what it needs names the deployment's storage, so the
-- deployment grants it to this role when it creates the named collection
-- (docs/exports.md):
--
--   GRANT NAMED COLLECTION ON flowsvc_exports TO flow_export;
--   GRANT WRITE ON S3('https://bucket\\.s3\\.example\\.com/flowsvc/.*') TO flow_export;
--
-- WRITE only, under the collection's URL: the user can neither read
-- object storage nor write anywhere else (query's TestExportLive).
CREATE ROLE IF NOT EXISTS flow_export;
GRANT CREATE TEMPORARY TABLE ON *.* TO flow_export;

-- flowsvc_dict is the user the dictionaries' source queries run as (see
-- schema.sql). It is the one user this file creates, because it has no
-- secret to keep out of a repository: no password, accepted only from the
-- server itself (HOST LOCAL; measured: refused from any other address),
-- read-only (readonly = 1, which it cannot change), and able to read only
-- the reference tables, their views and rib_routes.
--
-- What that leaves open: anything that can open a connection from the
-- server's own addresses can read the reference data as this user. That is
-- a process on the ClickHouse host or in its network namespace (a sidecar
-- in the same pod), or a ClickHouse user allowed the remote(), url() or
-- similar table functions, which can connect back to localhost. Grant no
-- such function to API or tenant users (flowsvc's roles never do; the S3
-- grant docs/exports.md gives flow_export writes only, and only under the
-- export bucket's URL, which must not be this server's). Where
-- that is not enough, give this user a password, and the dictionaries'
-- SOURCE a named collection holding it, from the deployment's config.
CREATE USER IF NOT EXISTS flowsvc_dict IDENTIFIED WITH no_password HOST LOCAL SETTINGS readonly = 1 CONST;
-- ALTER too, so a user an earlier roles.sql created gets the same settings.
ALTER USER flowsvc_dict SETTINGS readonly = 1 CONST;
GRANT SELECT ON flows.ref_prefixes TO flowsvc_dict;
GRANT SELECT ON flows.ref_devices TO flowsvc_dict;
GRANT SELECT ON flows.ref_interfaces TO flowsvc_dict;
GRANT SELECT ON flows.ref_imports TO flowsvc_dict;
GRANT SELECT ON flows.prefixes_current TO flowsvc_dict;
GRANT SELECT ON flows.devices_current TO flowsvc_dict;
GRANT SELECT ON flows.interfaces_current TO flowsvc_dict;
GRANT SELECT ON flows.rib_routes TO flowsvc_dict;
