CREATE TABLE notification_preferences (
    user_id BIGINT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    quota BOOLEAN NOT NULL DEFAULT TRUE,
    certificate BOOLEAN NOT NULL DEFAULT TRUE
);

CREATE TABLE notification_contacts (
    user_id BIGINT PRIMARY KEY REFERENCES users(id) ON DELETE CASCADE,
    address TEXT NOT NULL
);

CREATE TABLE notification_outbox (
    event_key TEXT PRIMARY KEY,
    user_id BIGINT REFERENCES users(id) ON DELETE CASCADE,
    recipient TEXT NOT NULL,
    template TEXT NOT NULL,
    params TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('pending','leased','submitting','sent','skipped','dead')),
    error TEXT NOT NULL DEFAULT '',
    attempts INTEGER NOT NULL DEFAULT 0,
    created_at BIGINT NOT NULL,
    available_at BIGINT NOT NULL,
    expires_at BIGINT NOT NULL DEFAULT 0,
    lease_until BIGINT NOT NULL DEFAULT 0,
    lease_token TEXT NOT NULL DEFAULT ''
);
CREATE INDEX notification_queue_idx ON notification_outbox(status, available_at, lease_until);
CREATE INDEX notification_recent_idx ON notification_outbox(created_at);
CREATE INDEX notification_user_idx ON notification_outbox(user_id);

CREATE TABLE notification_rate (
    recipient TEXT PRIMARY KEY,
    next_at BIGINT NOT NULL
);

CREATE TABLE notification_cooldowns (
    event_key TEXT PRIMARY KEY,
    next_at BIGINT NOT NULL
);

-- SQLite connections may have foreign key enforcement disabled.
CREATE TRIGGER delete_user_notifications AFTER DELETE ON users
BEGIN
    DELETE FROM notification_outbox WHERE user_id = OLD.id;
    DELETE FROM notification_contacts WHERE user_id = OLD.id;
    DELETE FROM notification_preferences WHERE user_id = OLD.id;
END;
