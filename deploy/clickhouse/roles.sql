-- Roles for the users flowsvc connects as. Apply after schema.sql, as a
-- user with access management. Users and their passwords belong to the
-- deployment, not to this repository: create them there and grant them
-- these roles, for example
--
--   CREATE USER flow_writer IDENTIFIED BY '...' DEFAULT ROLE flow_writer;
--   GRANT flow_writer TO flow_writer;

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
