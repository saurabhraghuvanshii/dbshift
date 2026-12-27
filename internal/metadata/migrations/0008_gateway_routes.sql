-- One endpoint for one logical database. Applications connect to its port, and
-- the gateway passes them on to the server in its current route.
CREATE TABLE dbshift.endpoints (
    id            uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    name          text        NOT NULL CONSTRAINT endpoints_name UNIQUE,
    port          integer     NOT NULL CONSTRAINT endpoints_port UNIQUE CHECK (port BETWEEN 1024 AND 65535),
    connection_id uuid        NOT NULL REFERENCES dbshift.connections,
    -- The gateway cannot see this. It says whose writes the endpoint carries.
    database      text        NOT NULL,
    epoch         bigint      NOT NULL,
    -- Why the gateway does not follow the current route, if it does not.
    problem       text        NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now(),
    -- A second endpoint could lead writes of one database to another server.
    CONSTRAINT endpoints_database UNIQUE (connection_id, database)
);

-- Every route an endpoint ever had. The content of an epoch never changes.
CREATE TABLE dbshift.route_epochs (
    endpoint_id uuid        NOT NULL REFERENCES dbshift.endpoints ON DELETE CASCADE,
    epoch       bigint      NOT NULL CHECK (epoch > 0),
    state       text        NOT NULL CHECK (state IN ('open', 'closed', 'removed')),
    host        text        NOT NULL,
    port        integer     NOT NULL,
    actor_label text        NOT NULL,
    reason      text        NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    -- When the gateway confirmed that it follows this route and no other.
    acked_at    timestamptz,
    PRIMARY KEY (endpoint_id, epoch)
);
ALTER TABLE dbshift.endpoints ADD FOREIGN KEY (id, epoch) REFERENCES dbshift.route_epochs DEFERRABLE INITIALLY DEFERRED;
