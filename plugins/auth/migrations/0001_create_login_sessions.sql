CREATE TABLE login_tokens (
    token_hash BLOB PRIMARY KEY NOT NULL,
    client INTEGER NOT NULL,
    expires_at TEXT NOT NULL
);
CREATE INDEX login_tokens_expires_at ON login_tokens (expires_at);

CREATE TABLE login_sessions (
    token_hash BLOB PRIMARY KEY NOT NULL,
    client INTEGER NOT NULL,
    last_active_at TEXT NOT NULL
);
CREATE INDEX login_sessions_last_active_at ON login_sessions (last_active_at);
