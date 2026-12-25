-- One row per DBShift install (decision D1: single tenant). The id identifies
-- this install in logs and, later, in evidence reports.
CREATE TABLE dbshift.installation (
    singleton  boolean     PRIMARY KEY DEFAULT true CHECK (singleton),
    id         uuid        NOT NULL DEFAULT gen_random_uuid(),
    created_at timestamptz NOT NULL DEFAULT now()
);

INSERT INTO dbshift.installation DEFAULT VALUES;
