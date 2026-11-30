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

-- flowsvc_dict is the user the dictionaries' source queries run as (see
-- schema.sql). It is the one user this file creates, because it has no
-- secret to keep out of a repository: no password, accepted only from the
-- server itself (HOST LOCAL; measured: refused from any other address), and
-- able to read only the reference tables, their views and rib_routes.
CREATE USER IF NOT EXISTS flowsvc_dict IDENTIFIED WITH no_password HOST LOCAL;
GRANT SELECT ON flows.ref_prefixes TO flowsvc_dict;
GRANT SELECT ON flows.ref_devices TO flowsvc_dict;
GRANT SELECT ON flows.ref_interfaces TO flowsvc_dict;
GRANT SELECT ON flows.ref_imports TO flowsvc_dict;
GRANT SELECT ON flows.prefixes_current TO flowsvc_dict;
GRANT SELECT ON flows.devices_current TO flowsvc_dict;
GRANT SELECT ON flows.interfaces_current TO flowsvc_dict;
GRANT SELECT ON flows.rib_routes TO flowsvc_dict;
