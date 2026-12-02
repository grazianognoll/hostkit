CREATE TABLE manual_dns_records (
    domain_id BIGINT NOT NULL REFERENCES domains(id) ON DELETE CASCADE,
    id TEXT NOT NULL,
    record TEXT NOT NULL,
    PRIMARY KEY (domain_id, id)
);
