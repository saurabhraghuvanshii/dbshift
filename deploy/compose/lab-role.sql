-- The role DBShift connects as: not a superuser. Safe to run again.
\set ON_ERROR_STOP on
\getenv password POSTGRES_PASSWORD
SELECT 'CREATE ROLE dbshift' WHERE to_regrole('dbshift') IS NULL \gexec
ALTER ROLE dbshift LOGIN REPLICATION CREATEDB PASSWORD :'password';
GRANT pg_monitor TO dbshift;
-- PostgreSQL 15 lets only superusers create subscriptions.
SELECT 'GRANT pg_create_subscription TO dbshift' WHERE to_regrole('pg_create_subscription') IS NOT NULL \gexec
