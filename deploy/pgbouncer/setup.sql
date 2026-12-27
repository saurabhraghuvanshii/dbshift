-- Lets a pool look up password hashes. Run it as a superuser in the database
-- that gets the pool, on the source. Then set the role's password with psql's
-- \password dbshift_pool, which does not send it in clear text.
DO $$ BEGIN
    IF NOT EXISTS (SELECT FROM pg_roles WHERE rolname = 'dbshift_pool') THEN
        CREATE ROLE dbshift_pool LOGIN;
    END IF;
END $$;
CREATE SCHEMA IF NOT EXISTS dbshift_pool;
-- Superusers and expired passwords stay out: they cannot use the pool.
CREATE OR REPLACE FUNCTION dbshift_pool.lookup(wanted name)
    RETURNS TABLE (name name, hash text)
    LANGUAGE sql STABLE SECURITY DEFINER SET search_path = pg_catalog, pg_temp
AS $$
    SELECT rolname, rolpassword FROM pg_catalog.pg_authid
    WHERE rolname = wanted AND rolcanlogin AND NOT rolsuper AND NOT rolreplication
      AND (rolvaliduntil IS NULL OR rolvaliduntil > now())
$$;
REVOKE ALL ON FUNCTION dbshift_pool.lookup(name) FROM PUBLIC;
REVOKE ALL ON SCHEMA dbshift_pool FROM PUBLIC;
GRANT USAGE ON SCHEMA dbshift_pool TO dbshift_pool;
GRANT EXECUTE ON FUNCTION dbshift_pool.lookup(name) TO dbshift_pool;
