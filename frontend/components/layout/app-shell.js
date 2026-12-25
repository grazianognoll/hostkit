"use client";

import Link from "next/link";
import { usePathname } from "next/navigation";
import { useEffect, useState } from "react";
import { useSession } from "../../hooks/use-session";
import { canOpen, navigationFor } from "../../lib/nav.mjs";
import { Button, IconButton } from "../ui/button";
import { Dialog } from "../ui/dialog";
import { Icon } from "../ui/icons";
import { PageHeader } from "../ui/data";
import { Alert, Skeleton } from "../ui/feedback";
import { Brand } from "./auth-layout";
import { useBranding } from "./branding";
import { PageTitle } from "./page-title";
import { ThemePicker } from "./theme";

function pathActive(path, href) {
  if (href === "/") return path === "/";
  if (href === "/reseller") return path === "/reseller";
  return path === href || path.startsWith(href + "/");
}

function NavLinks({ links, path, onNavigate }) {
  return <ul>{links.map(([label, href, icon]) => {
    const active = pathActive(path, href);
    return <li key={href}><Link href={href} onClick={onNavigate} data-active={active || undefined}
      aria-current={path === href ? "page" : undefined}><Icon name={icon} />{label}</Link></li>;
  })}</ul>;
}

function PrimaryNav({ groups, path, onNavigate }) {
  return <nav aria-label="Primary" className="primary-nav">
    {groups.map(([group, links]) => {
      const inGroup = links.some(([, href]) => pathActive(path, href));
      if (group === "System") {
        return <details key={group} className="nav-group" open={inGroup || undefined}>
          <summary>{group}</summary>
          <NavLinks links={links} path={path} onNavigate={onNavigate} />
        </details>;
      }
      return <div key={group || "overview"}>
        {group && group !== links[0][0] && <p>{group}</p>}
        <NavLinks links={links} path={path} onNavigate={onNavigate} />
      </div>;
    })}
  </nav>;
}

export function SessionGate({ children }) {
  const path = usePathname();
  const session = useSession();
  const branding = useBranding();
  if (path === "/login" || path === "/setup" || path === "/signup" || path === "/auth/reset-password" || path === "/auth/forgot-password" || path.startsWith("/mfa/")) return children;
  const { loading, error, user, role, impersonating, refresh } = session;
  if (loading || error?.status === 401) return <div className="app-frame shell-loading">
    <aside className="app-sidebar"><Brand /><Skeleton label="Loading navigation" rows={7} /></aside>
    <header className="app-topbar"><span>{branding.brand_name || "HostKit"}</span></header>
    <main className="app-main"><Skeleton label="Checking your session" rows={4} /></main>
  </div>;
  if (error || !user) {
    if (path === "/billing" && error?.status === 403 && error.message === "account suspended") return children;
    const enrolling = error?.code === "mfa_enrollment_required";
    return <AppShell title={enrolling ? "Two-factor setup required" : "Account unavailable"}>
      <Alert tone={enrolling ? "info" : "danger"}>{error?.message || "Unable to load your account."}</Alert>
      <div className="ui-actions">
        {enrolling ? <Link href="/mfa/totp">Continue setup</Link> : <Button onClick={refresh}>Try again</Button>}
        <Link href="/login">Return to sign in</Link>
      </div>
    </AppShell>;
  }
  if (!canOpen(path, role, impersonating)) return <AppShell title="You don’t have access">
    <Alert tone="warning">This page is unavailable for your current account.</Alert>
    <Link href={role === "admin" && !impersonating ? "/admin/dashboard" : role === "reseller" ? "/reseller" : "/"}>Go to overview</Link>
  </AppShell>;
  return children;
}

export function AppShell({ title, subtitle, actions, children }) {
  const path = usePathname();
  const { role, username, profile, impersonating, logout, stopImpersonation } = useSession();
  const groups = navigationFor(role, impersonating);
  const [drawer, setDrawer] = useState(false);
  const [userMenu, setUserMenu] = useState(false);
  const [leaving, setLeaving] = useState(false);
  const [leaveError, setLeaveError] = useState("");
  useEffect(() => { setDrawer(false); setUserMenu(false); }, [path]);
  useEffect(() => {
    const desktop = matchMedia("(min-width: 1024px)");
    function resize() { if (desktop.matches) setDrawer(false); }
    desktop.addEventListener("change", resize);
    return () => desktop.removeEventListener("change", resize);
  }, []);
  async function leave(action) {
    setLeaving(true);
    setLeaveError("");
    try { await action(); }
    catch (error) { setLeaveError(error.message); setLeaving(false); }
  }
  const roleName = role === "admin" && !impersonating ? "Administrator" : role === "reseller" ? "Reseller" : "Customer";
  const home = role === "admin" && !impersonating ? "/admin/dashboard" : role === "reseller" ? "/reseller" : "/";
  const viewing = profile?.tenant_name || username;
  return <div className="app-frame">
    <PageTitle title={title} />
    <a className="skip-link" href="#main">Skip to content</a>
    <aside className="app-sidebar">
      <Link href={home}><Brand /></Link>
      <PrimaryNav groups={groups} path={path} />
    </aside>
    <header className="app-topbar">
      <div className="topbar-start">
        {!!groups.length && <IconButton className="mobile-menu" icon="menu" label="Open navigation" aria-haspopup="dialog"
          aria-expanded={drawer} onClick={() => setDrawer(true)} />}
      </div>
      <div className="topbar-actions">
        {username && <Button className="account-trigger" variant="secondary" size="sm" title={username}
          aria-haspopup="dialog" aria-expanded={userMenu} onClick={() => setUserMenu(true)}>
          <Icon name="user" size={16} /><span>{username}</span><Icon name="chevron" size={14} />
        </Button>}
      </div>
    </header>
    <Dialog title="Navigation" open={drawer} onClose={() => setDrawer(false)} className="app-drawer">
      <PrimaryNav groups={groups} path={path} onNavigate={() => setDrawer(false)} />
    </Dialog>
    <Dialog title="Account" open={userMenu} onClose={() => setUserMenu(false)}>
      <div className="account-details"><strong>{username}</strong><span className="ui-badge tone-neutral">{roleName}</span></div>
      <ThemePicker />
      {leaveError && <Alert tone="danger">{leaveError}</Alert>}
      <div className="ui-actions"><Link href="/settings/profile" onClick={() => setUserMenu(false)}>Profile</Link>
        <Button variant="secondary" loading={leaving} onClick={() => leave(logout)}>Sign out</Button></div>
    </Dialog>
    <main className="app-main" id="main" tabIndex={-1}>
      {impersonating && <Alert tone="warning">
        <div className="ui-actions">Viewing as {viewing} ·
          <Button size="sm" variant="secondary" loading={leaving} onClick={() => leave(stopImpersonation)}>Back to admin</Button></div>
        {leaveError && <p>{leaveError}</p>}
      </Alert>}
      <PageHeader title={title} description={subtitle} actions={actions} />
      <div className="app-content">{children}</div>
    </main>
  </div>;
}
