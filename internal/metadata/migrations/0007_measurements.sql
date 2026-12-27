-- What DBShift last measured on each registered server. measure_token is a
-- fencing token: it grows with every claim, and when the connection changes.
CREATE TABLE dbshift.server_status (
    connection_id    uuid        PRIMARY KEY REFERENCES dbshift.connections ON DELETE CASCADE,
    measure_token    bigint      NOT NULL DEFAULT 0,
    next_measure_at  timestamptz NOT NULL DEFAULT now(),
    measured_at      timestamptz,
    measured         jsonb,
    -- Why the latest attempt gave no measurement.
    problem          text        NOT NULL DEFAULT '',
    failures         integer     NOT NULL DEFAULT 0,
    failing_since    timestamptz,
    -- PostgreSQL does not say how large its disk is, so people set these.
    wal_limit_bytes  bigint      NOT NULL DEFAULT 10737418240 CHECK (wal_limit_bytes > 0),
    lag_limit_bytes  bigint      NOT NULL DEFAULT 268435456 CHECK (lag_limit_bytes > 0)
);
CREATE INDEX server_status_next ON dbshift.server_status (next_measure_at);

-- Every connection has a status from the start.
CREATE FUNCTION dbshift.add_server_status() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    INSERT INTO dbshift.server_status (connection_id) VALUES (NEW.id);
    RETURN NULL;
END
$$;
CREATE TRIGGER connections_status AFTER INSERT ON dbshift.connections
    FOR EACH ROW EXECUTE FUNCTION dbshift.add_server_status();
INSERT INTO dbshift.server_status (connection_id) SELECT id FROM dbshift.connections;

-- A day of history. NULL means not known, which is not the same as zero.
CREATE TABLE dbshift.server_samples (
    connection_id   uuid        NOT NULL REFERENCES dbshift.connections ON DELETE CASCADE,
    at              timestamptz NOT NULL DEFAULT now(),
    kept_bytes      bigint, -- by the slot that keeps most
    behind_bytes    bigint, -- the reader that is furthest behind
    wal_dir_bytes   bigint,
    wal_per_second  double precision,
    PRIMARY KEY (connection_id, at)
);

CREATE TABLE dbshift.alerts (
    id            bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    connection_id uuid        NOT NULL REFERENCES dbshift.connections ON DELETE CASCADE,
    kind          text        NOT NULL,
    -- Which slot or reader, or empty for the whole server.
    subject       text        NOT NULL DEFAULT '',
    severity      text        NOT NULL CHECK (severity IN ('warning', 'critical')),
    message       text        NOT NULL,
    opened_at     timestamptz NOT NULL DEFAULT now(),
    resolved_at   timestamptz
);
CREATE UNIQUE INDEX alerts_open ON dbshift.alerts (connection_id, kind, subject) WHERE resolved_at IS NULL;
CREATE INDEX alerts_resolved ON dbshift.alerts (resolved_at);
