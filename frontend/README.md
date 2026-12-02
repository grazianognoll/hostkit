# Frontend

Next.js application for the HostKit panel.

## Commands

- `npm run dev`
- `npm run lint`
- `npm test`
- `npm run build`

## Panel navigation and sign-in

HostKit uses your system color preference by default. Choose System, Light, or Dark in the header to save a preference for this browser.

Sign-in opens the requested panel page or the overview for your role. The header account menu includes Sign out. An impersonating session shows a persistent banner. Stopping it ends that session and returns to sign-in. For a password reset, use the token provided by your administrator.

When you set up an authenticator, enter the displayed setup key manually in your authenticator app and verify a one-time code. After sign-in, you can generate recovery codes from your profile. Copy or download them when they are displayed and confirm you saved them. Generating another set invalidates the previous set.

The customer overview shows resource usage, setup progress, recent activity, and statuses for operations referenced in recent audit entries. Mail counts and mailbox setup appear when the mail API grants access. Resource widgets can be retried independently when data is unavailable.

## Customer workflows

Customer resource lists update while their tab is visible. Open a site’s Domains, Settings, and Status tabs to follow DNS setup, edit its runtime, or publish the site. Database connection details list the internal addresses for applications running on this host.

Destructive actions show the effect before submitting. Site deletion, database drops, and mail domain deletion also require typing the resource name. The Backups page groups snapshots by resource type and explains the selected restore mode before it queues the restore.

## Administrator workflows

The dashboard and job list refresh while the browser tab is visible. Open a job from the dashboard or Jobs to see its outcome and available recovery actions. The advanced job form lists the actions that can be queued manually.

Search the tenant directory by name, ID, or system account. Copy the initial password from the creation dialog before closing it. Tenant details are organized into tabs for services, limits, features, backups, billing, and activity. Starting an impersonation session requires a tenant creation audit record that identifies the client account.

Backup restores explain the destination and effect of the selected mode before queueing the job. The security report groups tenants by grade and gives remediation guidance for the primary account holder.
