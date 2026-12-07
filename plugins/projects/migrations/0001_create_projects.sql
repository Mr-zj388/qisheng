CREATE TABLE projects (
    id TEXT PRIMARY KEY NOT NULL,
    name TEXT NOT NULL,
    directory TEXT NOT NULL,
    directory_key TEXT NOT NULL,
    sort_order INTEGER NOT NULL,
    removed_at TEXT
);

CREATE UNIQUE INDEX projects_active_directory ON projects (directory_key) WHERE removed_at IS NULL;
