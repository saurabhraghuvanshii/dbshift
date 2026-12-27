-- A reader leads to a standby, which may be behind. Only people choose it.
ALTER TABLE dbshift.endpoints
    ADD COLUMN role text NOT NULL DEFAULT 'writer' CHECK (role IN ('writer', 'reader')),
    -- Applications that want to be pooled use this port instead.
    ADD COLUMN pool_port integer CONSTRAINT endpoints_pool_port UNIQUE CHECK (pool_port BETWEEN 1024 AND 65535),
    -- Password of the role that looks up the others' password hashes.
    ADD COLUMN pool_secret_id uuid UNIQUE REFERENCES dbshift.secrets,
    ADD CHECK (pool_port <> port),
    ADD CHECK ((pool_port IS NULL) = (pool_secret_id IS NULL));

-- Drain time, limits and the pool, without its password.
ALTER TABLE dbshift.route_epochs ADD COLUMN settings jsonb NOT NULL DEFAULT '{}';
