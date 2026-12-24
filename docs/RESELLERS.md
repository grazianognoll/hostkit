# Reseller tenancy

Phase 1 adds reseller accounts on top of the existing operator panel. Existing installations keep working through a seeded operator pseudo-reseller. Phase 2 adds white-label branding, reseller API keys with MCP isolation, and a commercial usage ledger.

## Ownership

- Every tenant and plan has a `reseller_id`. Existing rows are backfilled to `operator`.
- The operator reseller (`id = operator`) has no reseller login. Operator admins continue to use `/api/admin/*`.
- Reseller users have role `reseller` and a membership row. The API resolves `reseller_id` from storage on every request.

## Allocation ledger

Reseller limits of `0` mean unlimited. When a reseller creates a plan, omitted feature limits start from the system defaults and are clamped down to any finite reseller ceiling. An explicitly requested limit above that ceiling is rejected. Finite limits are reserved when a customer is created, using the assigned plan commitments for sites, disk, database, mail, RAM and CPU. Concurrent creates cannot oversubscribe those limits. Closing a customer releases the active reservation. Operators cannot reduce a reseller allocation below outstanding active commitments.

## White-label branding

Each reseller has branding fields: custom panel hostname, brand name, HTTPS logo URL, `#RRGGBB` primary color, support email and HTTPS support URL. `javascript:` and `data:` URLs are rejected. Custom domains are stored lowercased and must be unique.

`GET /api/public/branding` resolves the request `Host` header to an active reseller and otherwise returns default HostKit branding. Authenticated operators and the owning reseller can preview with `?reseller=<id>`.

The panel applies the resolved brand name, logo, primary accent and support link on sign-in, signup and the console header.

## API keys and MCP

Active resellers can create, list and revoke hashed API keys at `/api/reseller/api-keys`. Reseller keys accept `reseller:read`, `reseller:customers:write` and `reseller:plans:write`. A reseller key can call `/api/v1/reseller/*` and the matching MCP tools for its own tenants, plans, branding and usage. Foreign customer or plan IDs return `404`. Platform admin routes and another reseller's resources stay unavailable.

## Usage and billing

`GET /api/admin/resellers/{id}/usage` and `GET /api/reseller/usage` return the current period summary: active and suspended tenant counts, committed versus allocated disk, RAM, CPU, domains and mailboxes, wholesale monthly rate, and billing mode (`offline`, `stripe` or `payment_gateway`). Operators update billing settings with `PUT /api/admin/resellers/{id}/billing` and can record a ledger snapshot at `/api/admin/resellers/{id}/usage/snapshots`. Optional Stripe Connect downstream billing is documented in [Reseller billing](RESELLER-BILLING.md). Operator tenant Stripe and payment-gateway checkout flows stay on the platform account.

## APIs

- Operator: `/api/admin/resellers`, `/api/admin/resellers/{id}`, `/api/admin/resellers/{id}/members`, `/api/admin/resellers/{id}/branding`, `/api/admin/resellers/{id}/billing`, `/api/admin/resellers/{id}/usage`, `/api/admin/resellers/{id}/connect`
- Reseller: `/api/reseller/overview`, `/api/reseller/customers`, `/api/reseller/plans`, `/api/reseller/audit`, `/api/reseller/branding`, `/api/reseller/usage`, `/api/reseller/api-keys`, `/api/reseller/connect`
- Public: `/api/public/branding`
- Versioned reseller keys: `/api/v1/reseller/*`

Foreign customer or plan IDs return `404`. Suspended resellers cannot use `/api/reseller/*`. Reseller sign-in follows the same MFA requirement as administrators (`AUTH_REQUIRE_ADMIN_MFA`).

## Panel

- Operators manage resellers at `/admin/resellers`, including branding, billing, Connect onboarding and usage snapshots.
- Reseller users sign in to `/reseller` to review capacity, customers, plans, branding, usage, Connect payouts and API keys.

See [Reseller billing](RESELLER-BILLING.md) for optional Stripe Connect setup. Topology and tenant migration are in [Multi-server hosting](MULTI-SERVER.md).
