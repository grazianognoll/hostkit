# Optional OIDC SSO

HostKit keeps local username, password, and MFA login as the default. OIDC is an optional bridge for `Neonix-Labs/auth-portal` or any standards-compliant OpenID Connect provider. Leave `HOSTKIT_OIDC_ENABLED` unset to keep a standalone install unchanged.

## Client registration

Register HostKit as a confidential OIDC client that uses the authorization code flow with PKCE (`S256`).

| Setting | Requirement |
| --- | --- |
| Redirect URI | Exact match for `HOSTKIT_OIDC_REDIRECT_URL`. No wildcards. Typical value: `https://panel.example.com/api/auth/oidc/callback`. |
| Grant | Authorization code only. HostKit sends `code_challenge_method=S256`, `state`, and `nonce`. |
| Token endpoint auth | `client_secret_post`. |
| Scopes | `openid` is required. Default request is `openid email profile roles`. Include `roles` when the provider issues a `roles` claim. |
| Audience | Standard providers usually set `aud` to the client ID. auth-portal sets `aud` to the **app ID**, not the credential `client_id`. Set `HOSTKIT_OIDC_AUDIENCE` to that app ID. |
| Signing | ID tokens must be RS256 and verifiable from the provider JWKS. |

The login page calls `GET /api/auth/oidc/status`. When OIDC is enabled, **Sign in with SSO** appears and starts `GET /api/auth/oidc/start`. Local email/username + password and MFA stay available.

## Environment

| Variable | Purpose |
| --- | --- |
| `HOSTKIT_OIDC_ENABLED` | Set to `1` to enable SSO. Default off. |
| `HOSTKIT_OIDC_ISSUER_URL` | Issuer URL. HostKit loads `{issuer}/.well-known/openid-configuration`. |
| `HOSTKIT_OIDC_CLIENT_ID` | OIDC client ID. |
| `HOSTKIT_OIDC_CLIENT_SECRET` | OIDC client secret. |
| `HOSTKIT_OIDC_REDIRECT_URL` | Exact registered callback URL. |
| `HOSTKIT_OIDC_SCOPES` | Optional space- or comma-separated scopes. |
| `HOSTKIT_OIDC_AUDIENCE` | Expected ID token audience. Defaults to the client ID. |
| `HOSTKIT_OIDC_ADMIN_GROUPS` | Comma-separated `roles` or `groups` values that map to HostKit `admin`. Defaults to `admin,hostkit-admin`. |
| `HOSTKIT_OIDC_AUTO_PROVISION` | Set to `1` to create a local admin when the mapped role is admin and no local user matches. Client users are never auto-provisioned because they require a tenant. |
| `HOSTKIT_OIDC_FRONTEND_URL` | Browser origin used after callback. Defaults to `WEBAUTHN_ORIGIN`. |

Issuer and redirect URLs must use HTTPS, or loopback HTTP for local testing.

## Account bridging

1. HostKit looks up a stored identity for `(issuer, sub)`.
2. Otherwise it matches an existing local user by `preferred_username`, email, email local-part, or `sub`.
3. A successful match links the OIDC identity to that local account and creates a normal HostKit session.
4. Local password login continues to work for the same account.

OIDC role mapping never demotes an existing local administrator. A mapped admin role is applied only when auto-provisioning a new admin. Tenant client accounts stay `client`.

Administrators without enrolled MFA still receive an enrollment session when admin MFA is required. After the identity provider authenticates the user, HostKit issues an MFA-complete session for accounts that already have local factors.

## auth-portal setup

1. In the auth-portal admin UI, create an app for HostKit with redirect URI `https://panel.example.com/api/auth/oidc/callback`.
2. Allow scopes `openid`, `email`, `profile`, and `roles`. Define app roles such as `admin` and `client`.
3. Create a credential and copy `client_id` and `client_secret`.
4. Set HostKit:

```sh
HOSTKIT_OIDC_ENABLED=1
HOSTKIT_OIDC_ISSUER_URL=https://auth.neonixlabs.com
HOSTKIT_OIDC_CLIENT_ID=...
HOSTKIT_OIDC_CLIENT_SECRET=...
HOSTKIT_OIDC_REDIRECT_URL=https://panel.example.com/api/auth/oidc/callback
HOSTKIT_OIDC_AUDIENCE=your-auth-portal-app-id
HOSTKIT_OIDC_SCOPES="openid email profile roles"
HOSTKIT_OIDC_ADMIN_GROUPS=admin,hostkit-admin
```

5. Restart the API. Open the login page and confirm **Sign in with SSO** is shown. Sign in through auth-portal, then sign out and confirm local password + MFA still works.

Discovery endpoints used by auth-portal:

- `GET /.well-known/openid-configuration`
- `GET /api/oauth/authorize`
- `POST /api/oauth/token`
- `GET /api/oauth/jwks`
- `GET /api/oauth/userinfo`

## Manual QA

1. Start HostKit with OIDC disabled. Confirm the login page has no SSO button and local login works.
2. Enable OIDC against a disposable provider. Confirm the SSO button appears.
3. Sign in as a user whose username or email matches a local account. Confirm the existing role and tenant are preserved.
4. Tamper with `state` or reuse a callback. Confirm HostKit returns to `/login?sso_error=...`.
5. Sign in with local password + MFA after a successful SSO session.
