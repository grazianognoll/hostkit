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
