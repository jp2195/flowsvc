-- The dev stack's users, run after schema.sql and roles.sql. A deployment
-- creates its own, with its own passwords. A user never takes a role's name
-- (see roles.sql).
CREATE USER IF NOT EXISTS flowsvc_writer IDENTIFIED BY 'flowsvc_writer';
GRANT flow_writer TO flowsvc_writer;
SET DEFAULT ROLE flow_writer TO flowsvc_writer;
