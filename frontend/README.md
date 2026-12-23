# Frontend

Next.js application for the HostKit panel.

## Commands

- `npm run dev`
- `npm run lint`
- `npm test` — Node test runner over `frontend/tests`
- `npm audit --omit=dev --audit-level=moderate`
- `npm run build`

## Panel navigation and sign-in

HostKit uses your system color preference by default. Choose System, Light, or Dark in the header to save a preference for this browser.

Press Tab from the top of a page to reach Skip to content.

Sign-in opens the requested panel page or the overview for your role. The header account menu includes Sign out. An impersonating session shows a persistent banner. Stopping it ends that session and returns to sign-in. For a password reset, use the token provided by your administrator.

When you set up an authenticator, enter the displayed setup key manually in your authenticator app and verify a one-time code. After sign-in, you can generate recovery codes from your profile. Copy or download them when they are displayed and confirm you saved them. Generating another set invalidates the previous set.

The customer overview shows resource usage, setup progress, recent activity, and statuses for operations referenced in recent audit entries. Mail counts and mailbox setup appear when the mail API grants access. Resource widgets can be retried independently when data is unavailable.

## Customer workflows

Customer resource lists update while their tab is visible. Open a site’s Domains, Settings, Environment, Logs, Deployments, and Status tabs to follow DNS setup, edit its runtime, or publish the site. Database connection details list the internal addresses for applications running on this host.

Destructive actions show the effect before submitting. Site deletion, database drops, and mail domain deletion also require typing the resource name. The Backups page groups snapshots by resource type and explains the selected restore mode before it queues the restore.

## Administrator workflows

The dashboard and job list refresh while the browser tab is visible. Open a job from the dashboard or Jobs to see its outcome and available recovery actions. The advanced job form lists the actions that can be queued manually.

Search the tenant directory by name, ID, or system account. Copy the initial password from the creation dialog before closing it. Tenant details are organized into tabs for services, limits, features, backups, billing, and activity. Starting an impersonation session requires a tenant creation audit record that identifies the client account.

Backup restores explain the destination and effect of the selected mode before queueing the job. The security report groups tenants by grade and gives remediation guidance for the primary account holder.

## Browser and accessibility tests

From `frontend/`, install dependencies and Chromium, build the app, then run the browser suite.

```sh
npm ci
npm run test:e2e:install
npm run build
npm run test:e2e
```

Playwright starts the production build at `http://127.0.0.1:3111` and intercepts API calls with deterministic fixtures. The Go API and Docker are unnecessary. The suite checks every app page in desktop and mobile Chromium, runs axe WCAG 2.1 A/AA checks in light and dark themes, and exercises sign-in, keyboard navigation, and deletion confirmations.

When adding a page, update `e2e/routes.mjs` with its heading, role, and any fixture-backed parameters. Add any new API responses under `e2e/fixtures/`. Run a subset with `npm run test:e2e -- --project=mobile` and open the HTML report with `npx playwright show-report`. CI uploads the report and retry traces when the job fails.
