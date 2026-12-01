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

-- flow-api: read-only, like Grafana. readonly = 1, since it sets no
-- settings of its own.
CREATE USER IF NOT EXISTS flowsvc_api IDENTIFIED BY 'flowsvc_api' SETTINGS readonly = 1;
GRANT flow_read TO flowsvc_api;
SET DEFAULT ROLE flow_read TO flowsvc_api;
