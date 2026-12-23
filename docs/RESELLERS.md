# Reseller tenancy

Phase 1 adds reseller accounts on top of the existing operator panel. Existing installations keep working through a seeded operator pseudo-reseller.

## Ownership

- Every tenant and plan has a `reseller_id`. Existing rows are backfilled to `operator`.
- The operator reseller (`id = operator`) has no reseller login. Operator admins continue to use `/api/admin/*`.
- Reseller users have role `reseller` and a membership row. The API resolves `reseller_id` from storage on every request.

## Allocation ledger

Reseller limits of `0` mean unlimited. Finite limits are reserved when a customer is created, using the assigned plan commitments for sites, disk, database, mail, RAM and CPU. Concurrent creates cannot oversubscribe those limits. Closing a customer releases the active reservation. Operators cannot reduce a reseller allocation below outstanding active commitments.

## APIs

- Operator: `/api/admin/resellers`, `/api/admin/resellers/{id}`, `/api/admin/resellers/{id}/members`
- Reseller: `/api/reseller/overview`, `/api/reseller/customers`, `/api/reseller/plans`, `/api/reseller/audit`

Foreign customer or plan IDs return `404`. Suspended resellers cannot use `/api/reseller/*`. Reseller sign-in follows the same MFA requirement as administrators (`AUTH_REQUIRE_ADMIN_MFA`).

## Panel

- Operators manage resellers at `/admin/resellers`.
- Reseller users sign in to `/reseller` to review capacity, customers and plans.

See [the design](design/RESELLERS-MULTISERVER.md) for later branding, billing and multi-server phases.
