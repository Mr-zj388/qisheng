CREATE TABLE run_checkpoints (
    run_id TEXT NOT NULL,
    position INTEGER NOT NULL,
    item BLOB NOT NULL,
    PRIMARY KEY (run_id, position)
);
