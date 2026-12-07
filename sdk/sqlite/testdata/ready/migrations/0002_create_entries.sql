CREATE TABLE entries (
    id TEXT PRIMARY KEY,
    project_id TEXT NOT NULL REFERENCES projects (id)
);
INSERT INTO entries (id, project_id) SELECT 'first', id FROM projects;
