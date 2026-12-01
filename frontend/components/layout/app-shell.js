import Link from "next/link";

export function AppShell({ title, subtitle, children }) {
  return (
    <main className="page-wrap">
      <div className="page-container">
        <nav className="top-nav">
          <Link href="/" className="brand">HostKit</Link>
          <div className="top-nav__links">
          <Link href="/settings/profile">Profile</Link>
          <Link href="/settings/access">Access</Link>
          <Link href="/settings/password">Password</Link>
          <Link href="/settings/audit">Activity</Link>
          <Link href="/sites/domains">Domains</Link>
          <Link href="/email/forwarding">Forwarding</Link>
          <Link href="/mail/mailboxes">Mailboxes</Link>
          <Link href="/mail/domains">Mail Domains</Link>
          <Link href="/databases">Databases</Link>
          <Link href="/backups">Backups</Link>
          <Link href="/billing">My Billing</Link>
          <Link href="/admin/dashboard">Dashboard</Link>
          <Link href="/admin/backups">Tenant Backups</Link>
          <Link href="/admin/jobs">Jobs</Link>
          <Link href="/admin/health">Operations Health</Link>
          <Link href="/admin/tenants">Tenants</Link>
          <Link href="/admin/plans">Plans</Link>
          <Link href="/admin/billing">Billing</Link>
          <Link href="/admin/features">Features</Link>
          <Link href="/admin/agents">Agents</Link>
        </div>
      </nav>
        <header className="hero">
          <h1>{title}</h1>
          {subtitle ? <p>{subtitle}</p> : null}
        </header>
        {children}
      </div>
    </main>
  );
}
