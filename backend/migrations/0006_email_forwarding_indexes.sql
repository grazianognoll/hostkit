CREATE INDEX IF NOT EXISTS idx_email_forward_rules_tenant_id ON email_forward_rules(tenant_id);
CREATE INDEX IF NOT EXISTS idx_email_forward_rules_domain_id ON email_forward_rules(domain_id);
