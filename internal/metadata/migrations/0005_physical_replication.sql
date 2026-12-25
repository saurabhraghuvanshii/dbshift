-- Where the agent beside a target listens, and how a target reaches a source
-- if that differs from how DBShift does. Both are host:port or empty.
ALTER TABLE dbshift.connections
    ADD COLUMN agent_address       text NOT NULL DEFAULT '',
    ADD COLUMN replication_address text NOT NULL DEFAULT '',
    ADD CHECK (agent_address = '' OR purpose = 'target'),
    ADD CHECK (replication_address = '' OR purpose = 'source');

ALTER TABLE dbshift.runs
    -- End the run even if what it made cannot be removed.
    ADD COLUMN abort_forced boolean NOT NULL DEFAULT false,
    ADD COLUMN target_id    uuid REFERENCES dbshift.connections;
UPDATE dbshift.runs r SET target_id = m.target_id FROM dbshift.migrations m WHERE m.id = r.migration_id;
ALTER TABLE dbshift.runs ALTER COLUMN target_id SET NOT NULL;
CREATE UNIQUE INDEX runs_one_live_per_target ON dbshift.runs (target_id) WHERE finished_at IS NULL AND mode = 'live';
