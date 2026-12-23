CREATE TABLE attachments (
    id TEXT PRIMARY KEY,
    conversation_id TEXT NOT NULL,
    source TEXT NOT NULL,
    status TEXT NOT NULL,
    original_hash TEXT NOT NULL,
    original_mime TEXT NOT NULL,
    original_size_bytes INTEGER NOT NULL,
    view_hash TEXT NOT NULL,
    view_mime TEXT NOT NULL,
    view_size_bytes INTEGER NOT NULL,
    width INTEGER NOT NULL,
    height INTEGER NOT NULL,
    created_at TEXT NOT NULL,
    expires_at TEXT,
    committed_at TEXT
);

CREATE INDEX attachments_conversation ON attachments (conversation_id, status);
CREATE INDEX attachments_draft_expiry ON attachments (status, expires_at) WHERE status = 'draft';
CREATE INDEX attachments_original_hash ON attachments (original_hash);
CREATE INDEX attachments_view_hash ON attachments (view_hash);
