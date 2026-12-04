CREATE TABLE providers (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    protocol INTEGER NOT NULL,
    base_url TEXT NOT NULL
);

CREATE TABLE models (
    provider_id TEXT NOT NULL REFERENCES providers(id),
    model_id TEXT NOT NULL,
    name TEXT NOT NULL,
    PRIMARY KEY (provider_id, model_id)
);

CREATE TABLE settings (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    default_provider_id TEXT NOT NULL,
    default_model_id TEXT NOT NULL,
    FOREIGN KEY (default_provider_id, default_model_id) REFERENCES models(provider_id, model_id)
);
