CREATE TABLE alert_state (
    name TEXT NOT NULL,
    resource TEXT NOT NULL,
    last_sent_at BIGINT NOT NULL,
    observed_at BIGINT NOT NULL,
    last_state TEXT NOT NULL,
    count BIGINT NOT NULL,
    PRIMARY KEY (name, resource)
);
CREATE TABLE alert_history (
    name TEXT NOT NULL,
    resource TEXT NOT NULL,
    sent_at BIGINT NOT NULL,
    delivery TEXT NOT NULL,
    PRIMARY KEY (name, resource, sent_at)
);
CREATE INDEX alert_history_recent ON alert_history (sent_at DESC);
