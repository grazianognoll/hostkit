import Link from "next/link";

export function AppShell({ title, subtitle, children }) {
  return (
    <main className="page-wrap">
      <div className="page-container">
        <nav className="top-nav">
          <Link href="/" className="brand">HostKit</Link>
          <div className="top-nav__links">
          <Link href="/login">Login</Link>
          <Link href="/settings/access">Access</Link>
          <Link href="/sites/domains">Domains</Link>
          <Link href="/email/forwarding">Mail</Link>
          <Link href="/mail/mailboxes">Mailboxes</Link>
          <Link href="/admin/jobs">Jobs</Link>
          <Link href="/admin/tenants">Tenants</Link>
          <Link href="/admin/features">Features</Link>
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
