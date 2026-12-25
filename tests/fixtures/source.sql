-- FIXTURES: made-up databases for the lab and the tests. Safe to run again:
-- both databases are dropped and rebuilt.
DROP DATABASE IF EXISTS fixture_ready;
DROP DATABASE IF EXISTS fixture_incompatible;

-- Can be moved with logical replication.
CREATE DATABASE fixture_ready OWNER dbshift;
\connect fixture_ready
SET ROLE dbshift;
CREATE TABLE customers (id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY, name text NOT NULL);
CREATE INDEX customers_name ON customers (name);
CREATE TABLE orders (id bigint PRIMARY KEY, customer_id bigint NOT NULL REFERENCES customers, placed_at timestamptz NOT NULL)
    PARTITION BY RANGE (id);
CREATE TABLE orders_1 PARTITION OF orders FOR VALUES FROM (1) TO (1000);
INSERT INTO customers (name) SELECT 'Customer ' || n FROM generate_series(1, 100) n;
RESET ROLE;

-- Breaks a logical migration in every way the scanner looks for.
CREATE DATABASE fixture_incompatible OWNER dbshift;
\connect fixture_incompatible
CREATE EXTENSION hstore;
CREATE EXTENSION postgres_fdw;
SET ROLE dbshift;
CREATE TABLE no_key (value text);
CREATE TABLE deferrable_key (id int PRIMARY KEY DEFERRABLE);
CREATE TABLE identity_nothing (id int PRIMARY KEY);
ALTER TABLE identity_nothing REPLICA IDENTITY NOTHING;
CREATE TABLE identity_full (value text);
ALTER TABLE identity_full REPLICA IDENTITY FULL;
CREATE UNLOGGED TABLE scratch (id int PRIMARY KEY);
CREATE MATERIALIZED VIEW totals AS SELECT count(*) FROM no_key;
RESET ROLE;
CREATE SCHEMA private;
CREATE TABLE private.payroll (id int PRIMARY KEY);
CREATE SERVER elsewhere FOREIGN DATA WRAPPER postgres_fdw;
CREATE FOREIGN TABLE remote_items (id int) SERVER elsewhere;
CREATE FUNCTION noop() RETURNS event_trigger LANGUAGE plpgsql AS 'BEGIN END';
CREATE EVENT TRIGGER watch_ddl ON ddl_command_end EXECUTE FUNCTION noop();
\o /dev/null
SELECT lo_from_bytea(0, 'fixture');
\o
