"use client";

import Link from "next/link";
import { useRouter } from "next/navigation";
import { useEffect, useMemo } from "react";
import { AppShell } from "../components/layout/app-shell";
import { Button } from "../components/ui/button";
import { EmptyState, StatCard } from "../components/ui/data";
import { Alert, Skeleton, StatusPill } from "../components/ui/feedback";
import { Icon } from "../components/ui/icons";
import { useApi } from "../hooks/use-api";
import { useSession } from "../hooks/use-session";
import { formatBytes, formatDate } from "../lib/format.mjs";
import { activityLabel, diskLevel, recentJobReferences } from "../lib/overview.mjs";
import { statusInfo } from "../lib/status.mjs";

const empty = [];

function WidgetError({ request, children }) {
  return <Alert tone="danger"><p>{children}</p>
    <Button variant="secondary" size="sm" loading={request.refreshing} onClick={request.refresh}>Retry</Button>
  </Alert>;
}

function CountCard({ request, field, count, action, ...props }) {
  if (request.loading) return <div className="ui-card"><Skeleton label={`Loading ${props.label.toLowerCase()}`} rows={2} /></div>;
  return <StatCard {...props} value={request.error ? "Unavailable" : count ?? (request.data?.[field] || empty).length}
    detail={request.error ? <Button variant="secondary" size="sm" onClick={request.refresh}>Retry</Button> : action || props.detail} />;
}

function ChecklistItem({ label, done, href, unavailable }) {
  return <li><Link href={href}>{label}</Link>
    <span className={`ui-badge tone-${done ? "success" : "neutral"}`}>
      <Icon name={done ? "check" : "minus"} size={14} />{done ? "Done" : unavailable ? "Unavailable" : "To do"}
    </span>
  </li>;
}

function Overview() {
  const { username, profile } = useSession();
  const billing = useApi("/api/me/billing");
  const usage = useApi("/api/me/resource-usage");
  const sites = useApi("/api/me/sites");
  const databases = useApi("/api/me/databases");
  const mailDomains = useApi("/api/me/mailcow/domains");
  const hasMail = mailDomains.error?.status !== 403;
  const mailboxes = useApi(mailDomains.data ? "/api/me/mailcow/mailboxes" : null);
  const backups = useApi("/api/me/backups");
  const security = useApi("/api/me/security-score");
  const audit = useApi("/api/me/audit-logs?limit=20");

  const siteRows = sites.data?.items || empty;
  const databaseRows = databases.data?.databases || empty;
  const auditRows = audit.data?.audit_logs || empty;
  const runs = backups.data?.runs || empty;
  const domainPaths = useMemo(() => siteRows.map((site) => `/api/me/sites/${site.ID}/domains`), [siteRows]);
  const domains = useApi(domainPaths.length ? domainPaths : null);
  const domainRows = (domains.data || empty).flatMap((result) => result.value?.items || empty);
  const domainErrors = domains.data?.some((result) => result.status === "rejected");
  const jobs = useMemo(() => recentJobReferences(auditRows), [auditRows]);
  const jobPaths = useMemo(() => jobs.map((job) => `/api/me/jobs/${job.id}`), [jobs]);
  const jobResults = useApi(jobPaths.length ? jobPaths : null, { interval: 15000 });
  const mfa = security.data?.checks?.find((check) => check.name === "mfa_enabled");
  const backupRuns = runs.filter((run) => run.type === "backup_run");
  const lastBackup = backupRuns.find((run) => run.status === "succeeded");
  const latestRun = runs[0];
  const disk = usage.data?.usage;
  const diskWarning = diskLevel(disk);
  const lastBackupTime = lastBackup?.finished_at || lastBackup?.created_at;

  const attention = [
    ...siteRows.filter((site) => statusInfo(site.DeploymentStatus).tone === "danger")
      .map((site) => [`site-${site.ID}`, site.Name, "/sites/domains", site.DeploymentStatus]),
    ...databaseRows.filter((db) => statusInfo(db.Status).tone === "danger" || db.Status === "over_quota")
      .map((db) => [`db-${db.ID}`, db.DBName, "/databases", db.Status]),
    ...domainRows.filter((domain) => !domain.Verified || domain.DNSStatus !== "configured")
      .map((domain) => [`domain-${domain.ID}`, `${domain.Hostname} · ${domain.Verified ? "Check DNS" : "Verify ownership"}`, "/sites/domains", null]),
    ...jobs.flatMap((job, index) => {
      const result = jobResults.data?.[index]?.value;
      return statusInfo(result?.status).tone === "danger" ? [[`job-${job.id}`, job.label, job.href, result.status]] : [];
    }),
    ...(latestRun && statusInfo(latestRun.status).tone === "danger"
      ? [[`backup-${latestRun.id}`, latestRun.type === "backup_run" ? "Latest backup" : "Latest restore", "/backups", latestRun.status]] : []),
    ...(diskWarning ? [["disk", diskWarning === "limit" ? "Disk limit reached" : "Disk space is running low", "/sites/domains", null]] : []),
  ];

  const checklist = [
    siteRows.length > 0,
    domainRows.some((domain) => domain.Verified && domain.DNSStatus === "configured"),
    databaseRows.some((db) => ["active", "over_quota"].includes(db.Status)),
    ...(mailDomains.data && hasMail && mailboxes.error?.status !== 403 ? [mailboxes.data?.mailboxes?.length > 0] : []),
    Boolean(lastBackup),
    Boolean(mfa?.pass ?? (profile?.totp_enabled || profile?.passkey_enabled)),
  ];
  const gettingStartedDone = checklist.length > 0 && checklist.every(Boolean);
  const showMail = hasMail && mailboxes.error?.status !== 403;
  const recent = [
    ...jobs.map((job, index) => {
      const result = jobResults.data?.[index]?.value;
      return result ? { id: `job-${job.id}`, label: job.label, href: job.href, status: result.status } : null;
    }).filter(Boolean),
    ...auditRows.slice(0, 6).map((entry) => ({
      id: `audit-${entry.ID || entry.id}`,
      label: activityLabel(entry.Action || entry.action),
      time: entry.CreatedAt || entry.created_at,
    })),
  ];

  return <AppShell title="Overview" subtitle={profile?.tenant_name || "Hosting workspace"}>
    {attention.length > 0 && <section className="ui-card overview-group" aria-labelledby="attention-heading">
      <h2 id="attention-heading">Needs attention</h2>
      <ul className="overview-list">{attention.map(([id, label, href, status]) => <li key={id}>
        <Link href={href}>{label}</Link>{status ? <StatusPill status={status} /> : <Icon name="warning" />}
      </li>)}</ul>
      {domainErrors && <WidgetError request={domains}>Some site domains could not be checked.</WidgetError>}
    </section>}

    <section className="ui-card overview-group" aria-labelledby="workspace-heading">
      <div><h2 id="workspace-heading">Welcome, {username}</h2>
        {billing.loading ? <Skeleton label="Loading your plan" rows={1} /> : billing.error
          ? <WidgetError request={billing}>Plan details are unavailable.</WidgetError>
          : <p className="ui-hint">Plan · <Link href="/billing">{billing.data?.plan?.name || "View plan"}</Link></p>}
      </div>
      {usage.loading ? <Skeleton label="Measuring disk space" rows={2} /> : usage.error
        ? <WidgetError request={usage}>Disk usage is unavailable.</WidgetError>
        : disk && <div>
          <p><strong>Disk space</strong> · {formatBytes(disk.disk_bytes)} used{disk.disk_limit_bytes > 0 && <> of {formatBytes(disk.disk_limit_bytes)}</>}</p>
          {disk.disk_limit_bytes > 0 && <progress className="disk-progress" aria-label="Disk space used" value={disk.disk_bytes} max={disk.disk_limit_bytes} />}
          {disk.measured_at && <p className="ui-hint">Measured <time dateTime={disk.measured_at} title={formatDate(disk.measured_at)}>{formatDate(disk.measured_at, { relative: true })}</time></p>}
        </div>}
    </section>

    <section className="overview-stats" aria-label="Hosting resources">
      <CountCard request={sites} field="items" label="Sites" href="/sites/domains" icon="globe" action={<Link href="/sites/domains">Manage sites</Link>} />
      <CountCard request={databases} field="databases" label="Databases" href="/databases" icon="database" action={<Link href="/databases">Manage databases</Link>} />
      {showMail && <CountCard request={mailDomains.loading || mailDomains.error ? mailDomains : mailboxes}
        field="mailboxes" label="Mailboxes" href="/mail/mailboxes" icon="mail" action={<Link href="/mail/mailboxes">Manage email</Link>} />}
      <CountCard request={backups} count={backupRuns.length} label="Backups" href="/backups" icon="archive"
        action={<Link href="/backups">Manage backups</Link>}
        detail={lastBackupTime ? <>Last successful backup <time dateTime={lastBackupTime} title={formatDate(lastBackupTime)}>{formatDate(lastBackupTime, { relative: true })}</time></>
          : "No successful backup in recent history"} />
    </section>

    {!gettingStartedDone && <section className="ui-card overview-group" aria-labelledby="checklist-heading">
      <h2 id="checklist-heading">Getting started</h2>
      {sites.loading && databases.loading && backups.loading ? <Skeleton label="Loading checklist" /> :
        <ul className="overview-list">
          <ChecklistItem label="Create your first site" href="/sites/domains" done={siteRows.length > 0} unavailable={sites.loading || sites.error} />
          <ChecklistItem label="Connect a domain and verify DNS" href="/sites/domains"
            done={domainRows.some((domain) => domain.Verified && domain.DNSStatus === "configured")}
            unavailable={sites.error || sites.loading || domains.loading || domainErrors} />
          <ChecklistItem label="Create a database" href="/databases" done={databaseRows.some((db) => ["active", "over_quota"].includes(db.Status))}
            unavailable={databases.loading || databases.error} />
          {mailDomains.data && showMail && <ChecklistItem label="Create a mailbox" href="/mail/mailboxes" done={mailboxes.data?.mailboxes?.length > 0}
            unavailable={mailDomains.loading || mailDomains.error || mailboxes.loading || mailboxes.error} />}
          <ChecklistItem label="Run a backup" href="/backups" done={Boolean(lastBackup)} unavailable={backups.loading || backups.error} />
          <ChecklistItem label="Enable two-factor authentication" href="/settings/profile"
            done={mfa?.pass ?? (profile?.totp_enabled || profile?.passkey_enabled)} unavailable={!mfa && !profile} />
        </ul>}
    </section>}

    <section className="ui-card overview-group" aria-labelledby="activity-heading">
      <h2 id="activity-heading">Recent activity</h2>
      {audit.loading || jobResults.loading ? <Skeleton label="Loading activity" /> : audit.error
        ? <WidgetError request={audit}>Account activity could not be loaded.</WidgetError> : recent.length
        ? <ul className="overview-list">{recent.map((item) => <li key={item.id}>
          {item.href ? <Link href={item.href}>{item.label}</Link> : <span>{item.label}</span>}
          {item.status ? <StatusPill status={item.status} /> : item.time &&
            <time className="ui-hint" dateTime={item.time} title={formatDate(item.time)}>{formatDate(item.time, { relative: true })}</time>}
        </li>)}</ul> : <EmptyState icon="activity" title="No activity yet" />}
      <Link href="/settings/audit">View activity log</Link>
    </section>
  </AppShell>;
}

export default function HomePage() {
  const router = useRouter();
  const { role, impersonating } = useSession();
  const redirect = role === "admin" && !impersonating;
  useEffect(() => { if (redirect) router.replace("/admin/dashboard"); }, [redirect, router]);
  if (role === "reseller" && !impersonating) {
    return <ResellerRedirect />;
  }
  return redirect ? <AppShell title="Overview"><Skeleton label="Opening the admin dashboard" /></AppShell> : <Overview />;
}

function ResellerRedirect() {
  const router = useRouter();
  useEffect(() => { router.replace("/reseller"); }, [router]);
  return <AppShell title="Overview"><Skeleton label="Opening the reseller home" /></AppShell>;
}
