-- What a database of a live logical run looked like when its schema was
-- copied. PostgreSQL does not replicate schema changes, so a difference means
-- that the target no longer fits.
CREATE TABLE dbshift.run_schemas (
    run_id   uuid  NOT NULL REFERENCES dbshift.runs ON DELETE CASCADE,
    database text  NOT NULL,
    -- Object name to digest of its definition.
    objects  jsonb NOT NULL,
    PRIMARY KEY (run_id, database)
);
