ALTER TABLE domains ADD COLUMN proof_checked_at INTEGER NOT NULL DEFAULT 0;
ALTER TABLE domains ADD COLUMN proof_missing_since INTEGER NOT NULL DEFAULT 0;
CREATE INDEX domains_due_ownership_checks ON domains(verification_status,checked_at) WHERE active;
