CREATE TABLE secrets (
    plugin_id TEXT NOT NULL,
    name TEXT NOT NULL,
    ciphertext BLOB NOT NULL,
    PRIMARY KEY (plugin_id, name)
) WITHOUT ROWID;
