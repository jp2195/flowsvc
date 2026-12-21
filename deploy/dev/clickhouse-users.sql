-- The dev stack's users, run after schema.sql and roles.sql. A deployment
-- creates its own, with its own passwords. A user never takes a role's name
-- (see roles.sql).
CREATE USER IF NOT EXISTS flowsvc_writer IDENTIFIED BY 'flowsvc_writer';
GRANT flow_writer TO flowsvc_writer;
SET DEFAULT ROLE flow_writer TO flowsvc_writer;

-- Grafana's datasource: read-only. readonly = 2, not 1: it forbids every
-- write just the same, but lets a query set its own limits, and the
-- ClickHouse plugin sets max_execution_time on every query (refused under 1).
CREATE USER IF NOT EXISTS flowsvc_grafana IDENTIFIED BY 'flowsvc_grafana' SETTINGS readonly = 2;
GRANT flow_read TO flowsvc_grafana;
SET DEFAULT ROLE flow_read TO flowsvc_grafana;

-- flow-api's default tenant: it reads flows and writes no table. readonly = 2
-- rather than 1 so that it can write an export's file (docs/tenants.md),
-- which also takes the named collection docs/exports.md creates; this stack
-- has none, so its exports fail until one is made.
CREATE USER IF NOT EXISTS flowsvc_api IDENTIFIED BY 'flowsvc_api' SETTINGS readonly = 2;
GRANT flow_read, flow_export TO flowsvc_api;
SET DEFAULT ROLE flow_read, flow_export TO flowsvc_api;

-- flow-api's reference-data connection, and flowctl ref's default user.
CREATE USER IF NOT EXISTS flowsvc_ref IDENTIFIED BY 'flowsvc_ref';
GRANT flow_ref TO flowsvc_ref;
SET DEFAULT ROLE flow_ref TO flowsvc_ref;

-- flow-events: reads every tenant's flows to derive events, and writes no
-- table. readonly = 2 so that a query may set its own limits.
CREATE USER IF NOT EXISTS flowsvc_events IDENTIFIED BY 'flowsvc_events' SETTINGS readonly = 2;
GRANT flow_read TO flowsvc_events;
SET DEFAULT ROLE flow_read TO flowsvc_events;
