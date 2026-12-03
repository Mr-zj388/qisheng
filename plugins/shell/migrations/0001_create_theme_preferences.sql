CREATE TABLE theme_preferences (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    preference TEXT NOT NULL CHECK (preference IN ('system', 'light', 'dark'))
) STRICT;

INSERT INTO theme_preferences (id, preference) VALUES (1, 'system');
