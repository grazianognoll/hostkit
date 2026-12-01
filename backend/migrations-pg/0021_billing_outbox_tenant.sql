CREATE INDEX billing_outbox_tenant_history ON billing_outbox(tenant_id, occurred_at DESC, event_id DESC);
CREATE INDEX billing_outbox_history ON billing_outbox(occurred_at DESC, event_id DESC);
