DELETE FROM sessions;
DELETE FROM password_reset_tokens;
ALTER TABLE sessions ADD COLUMN impersonator_id INTEGER NOT NULL DEFAULT 0;
CREATE INDEX sessions_user_idx ON sessions(user_id);
