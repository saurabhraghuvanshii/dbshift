CREATE TABLE dbshift.users (
    id            uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    issuer        text        NOT NULL,
    subject       text        NOT NULL,
    -- Labels from the identity provider. Never used for access decisions.
    email         text        NOT NULL DEFAULT '',
    name          text        NOT NULL DEFAULT '',
    created_at    timestamptz NOT NULL DEFAULT now(),
    last_login_at timestamptz NOT NULL DEFAULT now(),
    UNIQUE (issuer, subject)
);

-- A user without a row here has no access.
CREATE TABLE dbshift.role_assignments (
    user_id     uuid        PRIMARY KEY REFERENCES dbshift.users ON DELETE CASCADE,
    role        text        NOT NULL CHECK (role IN ('viewer', 'operator', 'approver', 'admin')),
    assigned_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE dbshift.sessions (
    token_hash bytea       PRIMARY KEY,
    user_id    uuid        NOT NULL REFERENCES dbshift.users ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL
);
CREATE INDEX sessions_expires_at ON dbshift.sessions (expires_at);

CREATE TABLE dbshift.api_tokens (
    id         uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    name       text        NOT NULL,
    token_hash bytea       NOT NULL UNIQUE,
    -- Tokens must never be able to approve, or to grant a role that can.
    role       text        NOT NULL CHECK (role IN ('viewer', 'operator')),
    created_by uuid        NOT NULL REFERENCES dbshift.users,
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    revoked_at timestamptz
);

-- AES-256-GCM. key_id tells which key sealed a row; it is not secret.
CREATE TABLE dbshift.secrets (
    id         uuid        PRIMARY KEY,
    key_id     text        NOT NULL,
    sealed     bytea       NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE dbshift.connections (
    id            uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    name          text        NOT NULL UNIQUE,
    purpose       text        NOT NULL CHECK (purpose IN ('source', 'target')),
    adapter       text        NOT NULL,
    host          text        NOT NULL,
    port          integer     NOT NULL CHECK (port BETWEEN 1 AND 65535),
    database      text        NOT NULL,
    username      text        NOT NULL,
    tls_mode      text        NOT NULL CHECK (tls_mode IN ('verify-full', 'disable')),
    ca_cert       text        NOT NULL DEFAULT '',
    secret_id     uuid        NOT NULL UNIQUE REFERENCES dbshift.secrets,
    discovery     jsonb       NOT NULL,
    discovered_at timestamptz NOT NULL DEFAULT now(),
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now()
);

CREATE TABLE dbshift.audit_log (
    id          bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    occurred_at timestamptz NOT NULL DEFAULT now(),
    actor_type  text        NOT NULL CHECK (actor_type IN ('user', 'token', 'system', 'anonymous')),
    actor_id    text        NOT NULL DEFAULT '',
    actor_label text        NOT NULL DEFAULT '',
    action      text        NOT NULL,
    target      text        NOT NULL DEFAULT '',
    outcome     text        NOT NULL CHECK (outcome IN ('success', 'denied', 'failed')),
    reason      text        NOT NULL DEFAULT '',
    detail      jsonb       NOT NULL DEFAULT '{}'
);

-- Guards against mistakes and application bugs. A database superuser or the
-- table owner can still remove it.
CREATE FUNCTION dbshift.reject_audit_change() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'audit_log is append-only';
END
$$;
CREATE TRIGGER audit_log_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON dbshift.audit_log
    FOR EACH STATEMENT EXECUTE FUNCTION dbshift.reject_audit_change();
