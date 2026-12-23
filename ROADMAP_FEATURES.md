# HostKit feature roadmap

See [feature status](FEATURES_MISSING.md) for shipped features, operator setup and known gaps. The items below are open Phase 2+ work after `v1.0.0`.

## Operations and security

- Extend drift coverage to PostgreSQL table ACLs and add guarded recovery for operator-reviewed drift.
- Add a general database credential rotation workflow.
- Add certificate health and expiry reporting, end-to-end mail delivery probes, and broader deployment recovery tests.
- Validate single-host production deployment and document a multi-node failover model before offering managed failover.

## Commercial and tenant workflows

- Add Stripe metered usage and HostKit-generated invoices. Hosted Checkout, Customer Portal, invoice history, tax, and coupons already ship.
- Add tenant team members with scoped roles.
- Add streamed file transfers, archive creation, and ZIP or tar.gz extraction.
- Add reseller branding, reseller billing, and reseller API keys/MCP.

## Longer-term product work

- Uptime checks and a notification center.
- Support tickets, tenant migration tools, and configurable notification templates.
- Operator IP allowlists, stronger SFTP authentication options, fail2ban integration, and customer self-service deletion.
