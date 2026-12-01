# HostKit feature roadmap

See [feature status](FEATURES_MISSING.md) for shipped features, operator setup and known gaps. The items below are open work.

## Operations and security

- Extend drift coverage to PostgreSQL table ACLs and add guarded recovery for operator-reviewed drift.
- Add temporary cleanup access to quota-blocked PostgreSQL databases and a general database credential rotation workflow.
- Add certificate health and expiry reporting, end-to-end mail delivery probes, and broader deployment recovery tests.
- Validate single-host production deployment and document a multi-node failover model before offering managed failover.

## Commercial and tenant workflows

- Add subscriptions, invoices and payment processor integration on top of the plan catalog, usage records and billing outbox.
- Add tenant team members with scoped roles and tenant automation credentials.
- Add a web file manager, a scoped log viewer, application installs, Git-based deployment and staging.
- Evaluate DNS zone management and a Docker Mailserver implementation after validating existing mail operations.


## Longer-term product work

- Customer cron controls, uptime checks and a notification center.
- Reseller and white-label support, support tickets, tenant migration tools and configurable notification templates.
- Operator IP allowlists, stronger SFTP authentication options, fail2ban integration, and tenant data export and deletion workflows.
