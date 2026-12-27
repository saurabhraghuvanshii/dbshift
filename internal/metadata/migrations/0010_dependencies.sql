-- Who was seen using a server. Each row is a kind of client, not a session.
CREATE TABLE dbshift.consumers (
    id            bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    connection_id uuid        NOT NULL REFERENCES dbshift.connections ON DELETE CASCADE,
    -- direct: not through the gateway. unclear: DBShift cannot tell.
    via           text        NOT NULL CHECK (via IN ('direct', 'gateway', 'pool', 'unclear')),
    endpoint_id   uuid        REFERENCES dbshift.endpoints ON DELETE CASCADE,
    -- Null if it is hidden, or if a direct client uses the server's own socket.
    address       inet,
    -- Empty if only the gateway saw the client.
    role          text        NOT NULL,
    database      text        NOT NULL,
    application   text        NOT NULL,
    -- Reads WAL instead of running queries.
    replication   boolean     NOT NULL,
    -- In the latest sample that had any.
    connections   integer     NOT NULL,
    first_seen    timestamptz NOT NULL DEFAULT now(),
    last_seen     timestamptz NOT NULL DEFAULT now(),
    CHECK ((endpoint_id IS NOT NULL) = (via IN ('gateway', 'pool'))),
    UNIQUE NULLS NOT DISTINCT (connection_id, via, endpoint_id, address, role, database, application, replication)
);
CREATE INDEX ON dbshift.consumers (endpoint_id);

-- How much of a server's use the samples could show.
CREATE TABLE dbshift.consumer_coverage (
    connection_id   uuid        PRIMARY KEY REFERENCES dbshift.connections ON DELETE CASCADE,
    since           timestamptz NOT NULL DEFAULT now(),
    sampled_at      timestamptz NOT NULL DEFAULT now(),
    -- By the server's clock.
    server_at       timestamptz NOT NULL,
    -- PostgreSQL's own count of sessions, to compare the next one with.
    sessions_total  bigint      NOT NULL,
    -- Sessions since then, all and those that a sample showed.
    opened          bigint      NOT NULL DEFAULT 0,
    seen            bigint      NOT NULL DEFAULT 0,
    unwatched       interval    NOT NULL DEFAULT '0',
    full_view       boolean     NOT NULL,
    gateway_problem text        NOT NULL DEFAULT '',
    -- When a client was last left out because there were too many.
    overflow_at     timestamptz
);

-- What people say uses a database. It counts as seen if every filled field fits.
CREATE TABLE dbshift.dependencies (
    id            uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    connection_id uuid        NOT NULL REFERENCES dbshift.connections ON DELETE CASCADE,
    name          text        NOT NULL,
    owner         text        NOT NULL,
    note          text        NOT NULL,
    database      text        NOT NULL,
    role          text        NOT NULL,
    application   text        NOT NULL,
    address       cidr,
    created_at    timestamptz NOT NULL DEFAULT now(),
    CHECK (role <> '' OR application <> '' OR address IS NOT NULL),
    UNIQUE (connection_id, name)
);
