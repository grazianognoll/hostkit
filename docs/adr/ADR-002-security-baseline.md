# ADR-002: Security Baseline (Auth, Sessions, Logging)

- Status: Accepted
- Date: 2026-02-04

## Context

HostKit is a multi-tenant panel with user authentication and privileged infrastructure side effects.  
v1 needs a clear baseline before feature implementation starts.

## Decision

- Password auth is required; TOTP and WebAuthn are optional MFA factors.
- Session cookies must be `HttpOnly`, `Secure`, and `SameSite`.
- CSRF protection is required on mutating endpoints.
- Login must be rate-limited with lockout/backoff behavior.
- Tenant isolation is mandatory in all reads/writes.
- Mutating operations must generate both job events and audit logs.
- Audit logs are retained for 30 days (minimum) with scheduled cleanup.

## Consequences

- Stronger default security posture from the first implementation slices.
- Additional engineering effort in auth middleware and test coverage.
- Improved incident traceability through consistent audit events.
