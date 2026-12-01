CREATE TABLE postgres_cleanup_windows (
    database_id BIGINT NOT NULL,
    tenant_id BIGINT NOT NULL,
    opened_by BIGINT NOT NULL,
    opened_by_customer INTEGER NOT NULL CHECK (opened_by_customer IN (0, 1)),
    opened_at BIGINT NOT NULL,
    expires_at BIGINT NOT NULL,
    closed_at BIGINT,
    closed_reason TEXT CHECK (closed_reason IN ('expired', 'under_quota', 'closed_by_user', 'closed_by_admin')),
    PRIMARY KEY (database_id, opened_at),
    CHECK (expires_at > opened_at),
    CHECK ((closed_at IS NULL) = (closed_reason IS NULL))
);
CREATE UNIQUE INDEX postgres_cleanup_one_open ON postgres_cleanup_windows (database_id) WHERE closed_at IS NULL;
CREATE INDEX postgres_cleanup_due ON postgres_cleanup_windows (expires_at) WHERE closed_at IS NULL;
CREATE INDEX postgres_cleanup_customer_opens ON postgres_cleanup_windows (tenant_id, opened_at) WHERE opened_by_customer = 1;
