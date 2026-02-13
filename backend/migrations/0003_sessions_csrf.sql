ALTER TABLE sessions ADD COLUMN csrf_token TEXT NOT NULL DEFAULT '';

CREATE INDEX IF NOT EXISTS idx_sessions_token_id ON sessions(token_id);
