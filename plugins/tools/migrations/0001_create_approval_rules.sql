CREATE TABLE approval_rules (
    id TEXT PRIMARY KEY,
    scope INTEGER NOT NULL,
    target TEXT NOT NULL,
    identity TEXT NOT NULL,
    created_at TEXT NOT NULL,
    UNIQUE (scope, identity)
);

CREATE TABLE settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    approval_mode INTEGER NOT NULL CHECK (approval_mode BETWEEN 1 AND 3)
);
INSERT INTO settings (id, approval_mode) VALUES (1, 1);
