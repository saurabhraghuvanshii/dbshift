-- One attempt to carry out a plan. A worker owns a run while it holds the
-- lease. lease_token is the fencing token: it grows with every claim, and only
-- the holder of the latest one may write.
CREATE TABLE dbshift.runs (
    id               uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    migration_id     uuid        NOT NULL REFERENCES dbshift.migrations ON DELETE CASCADE,
    mode             text        NOT NULL CHECK (mode IN ('dry_run', 'live')),
    state            text        NOT NULL CHECK (state IN (
        'PREFLIGHT', 'BOOTSTRAP', 'SYNCING', 'READY', 'FENCING', 'FINAL_VALIDATION', 'PROMOTING', 'ROUTING',
        'VERIFYING', 'COMPLETED', 'FAILED', 'ABORTED', 'NEEDS_INTERVENTION')),
    -- Where to continue after an intervention.
    resume_state     text        NOT NULL DEFAULT '',
    -- What was found by the preflight and is shown to approvers.
    subject          jsonb,
    plan_hash        text        NOT NULL DEFAULT '',
    needs_approval   text        NOT NULL DEFAULT '' CHECK (needs_approval IN ('', 'bootstrap', 'cutover')),
    abort_requested  boolean     NOT NULL DEFAULT false,
    last_error       text        NOT NULL DEFAULT '',
    next_attempt_at  timestamptz NOT NULL DEFAULT now(),
    lease_owner      text        NOT NULL DEFAULT '',
    lease_token      bigint      NOT NULL DEFAULT 0,
    lease_expires_at timestamptz NOT NULL DEFAULT '-infinity',
    created_at       timestamptz NOT NULL DEFAULT now(),
    finished_at      timestamptz,
    CHECK ((finished_at IS NOT NULL) = (state IN ('COMPLETED', 'FAILED', 'ABORTED'))),
    CHECK ((resume_state <> '') = (state = 'NEEDS_INTERVENTION')),
    CHECK (needs_approval = '' OR plan_hash <> '')
);
CREATE UNIQUE INDEX runs_one_active ON dbshift.runs (migration_id) WHERE finished_at IS NULL;
CREATE INDEX runs_migration ON dbshift.runs (migration_id, created_at DESC);

-- Written before a step starts. A row without done_at means the step may have
-- taken effect, so it must be reconciled before it is tried again.
CREATE TABLE dbshift.steps (
    run_id     uuid        NOT NULL REFERENCES dbshift.runs ON DELETE CASCADE,
    state      text        NOT NULL,
    -- Attempts include those cut short by a crash. Failures reported an error.
    attempts   integer     NOT NULL DEFAULT 1,
    failures   integer     NOT NULL DEFAULT 0,
    detail     text        NOT NULL DEFAULT '',
    started_at timestamptz NOT NULL DEFAULT now(),
    done_at    timestamptz,
    PRIMARY KEY (run_id, state)
);

CREATE TABLE dbshift.approvals (
    id         uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    run_id     uuid        NOT NULL REFERENCES dbshift.runs ON DELETE CASCADE,
    gate       text        NOT NULL CHECK (gate IN ('bootstrap', 'cutover')),
    plan_hash  text        NOT NULL,
    -- API tokens are not users, so they cannot appear here.
    user_id    uuid        NOT NULL REFERENCES dbshift.users,
    reason     text        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    used_at    timestamptz
);
CREATE INDEX approvals_run ON dbshift.approvals (run_id, gate);

-- The outbox. Each event commits with the change it describes, while that
-- change holds the run's row lock, so ids are in order within a migration.
CREATE TABLE dbshift.events (
    id           bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    migration_id uuid        NOT NULL REFERENCES dbshift.migrations ON DELETE CASCADE,
    run_id       uuid        NOT NULL REFERENCES dbshift.runs ON DELETE CASCADE,
    kind         text        NOT NULL,
    state        text        NOT NULL,
    message      text        NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX events_migration ON dbshift.events (migration_id, id);
CREATE INDEX events_run ON dbshift.events (run_id, id);

-- Readers that stopped at or before this event have missed deleted ones.
ALTER TABLE dbshift.migrations ADD COLUMN events_pruned_through bigint NOT NULL DEFAULT 0;

-- Commands that already took effect, so that repeating one changes nothing.
CREATE TABLE dbshift.idempotency_keys (
    actor_type   text        NOT NULL,
    actor_id     text        NOT NULL,
    key          text        NOT NULL,
    request_hash bytea       NOT NULL,
    created_at   timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (actor_type, actor_id, key)
);
CREATE INDEX idempotency_keys_created_at ON dbshift.idempotency_keys (created_at);
