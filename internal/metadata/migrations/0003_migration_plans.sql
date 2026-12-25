-- A plan says what to move and how. It never changes: to alter one, make a new
-- one, so that a report always describes the plan it belongs to.
CREATE TABLE dbshift.migrations (
    id         uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    name       text        NOT NULL UNIQUE,
    strategy   text        NOT NULL CHECK (strategy IN ('physical', 'logical')),
    source_id  uuid        NOT NULL REFERENCES dbshift.connections,
    target_id  uuid        NOT NULL REFERENCES dbshift.connections,
    -- Physical replication always moves every database, so none are listed.
    databases  text[]      NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    CHECK (source_id <> target_id),
    CHECK ((strategy = 'logical') = (cardinality(databases) > 0))
);
CREATE INDEX migrations_source_id ON dbshift.migrations (source_id);
CREATE INDEX migrations_target_id ON dbshift.migrations (target_id);

CREATE TABLE dbshift.preflight_reports (
    id                bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    migration_id      uuid        NOT NULL REFERENCES dbshift.migrations ON DELETE CASCADE,
    verdict           text        NOT NULL CHECK (verdict IN ('compatible', 'blocked')),
    report            jsonb       NOT NULL,
    -- The connections as they were when scanned. If either has changed since,
    -- the report is out of date.
    source_updated_at timestamptz NOT NULL,
    target_updated_at timestamptz NOT NULL,
    created_at        timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX preflight_reports_latest ON dbshift.preflight_reports (migration_id, id DESC);
