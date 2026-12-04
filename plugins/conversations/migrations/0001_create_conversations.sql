CREATE TABLE conversations (
    id TEXT PRIMARY KEY,
    type INTEGER NOT NULL,
    project_id TEXT NOT NULL,
    project_directory TEXT NOT NULL,
    title TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    branch_leaf_event_id TEXT NOT NULL,
    deleted_at TEXT,
    last_sequence INTEGER NOT NULL
);

CREATE INDEX conversations_recent ON conversations (updated_at DESC, id DESC);

CREATE TABLE runs (
    id TEXT PRIMARY KEY,
    conversation_id TEXT NOT NULL REFERENCES conversations(id),
    status INTEGER NOT NULL
);
