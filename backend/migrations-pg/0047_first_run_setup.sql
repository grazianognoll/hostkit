CREATE TABLE setup_state (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    completed BOOLEAN NOT NULL DEFAULT FALSE,
    token_hash TEXT NOT NULL DEFAULT '',
    completed_at TIMESTAMPTZ,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);

INSERT INTO setup_state (id, completed, token_hash) VALUES (1, FALSE, '');

CREATE TABLE panel_settings (
    key TEXT PRIMARY KEY,
    value TEXT NOT NULL,
    secret BOOLEAN NOT NULL DEFAULT FALSE,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP
);
