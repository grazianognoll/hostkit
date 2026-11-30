# ADR-002: Security Baseline (Auth, Sessions, Logging)

- Status: Accepted
- Date: 2026-02-04

## Context

HostKit is a multi-tenant panel with user authentication and privileged infrastructure side effects.  
v1 needs a clear baseline before feature implementation starts.

## Decision

- Password authentication is required. Administrator MFA is enabled by default. TOTP and WebAuthn are available as optional factors for client accounts.
- Session cookies must be `HttpOnly`, `Secure`, and `SameSite`.
- CSRF protection is required on mutating endpoints.
- Login must be rate-limited with lockout/backoff behavior.
- Tenant isolation is mandatory in all reads/writes.
- Privileged tenant mutations run through scoped jobs. Authenticated mutations are subject to audit.
- Scheduled audit cleanup uses a configurable retention period. The current default is 365 days.

## Consequences

- Stronger default security posture from the first implementation slices.
- Additional engineering effort in auth middleware and test coverage.
- Improved incident traceability through consistent audit events.
