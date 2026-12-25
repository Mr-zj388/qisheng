CREATE TABLE mcp_servers (
    id TEXT PRIMARY KEY,
    config BLOB NOT NULL,
    is_credential_set INTEGER NOT NULL,
    config_generation TEXT NOT NULL DEFAULT ''
);
