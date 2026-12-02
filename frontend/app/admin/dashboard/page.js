"use client";

import Link from "next/link";
import { AppShell } from "../../../components/layout/app-shell";
import { AdminSection, Resource, Table, Updated } from "../../../components/admin-operations";
import { AdminLink, HealthPill } from "../../../components/admin-fields";
import { Button } from "../../../components/ui/button";
import { KeyValue, StatCard } from "../../../components/ui/data";
import { useApi } from "../../../hooks/use-api";
import { healthState, humanizeJobResult, jobIdentity, words } from "../../../lib/admin-data.mjs";

const interval = 10000;

export default function DashboardPage() {
  const dashboard = useApi("/api/admin/dashboard", { interval });
  const failures = useApi("/api/admin/jobs", { interval });
  const report = useApi("/api/admin/security-report", { interval });
  const dead = (failures.data?.jobs ?? []).map(jobIdentity).filter((job) => job.status === "dead").length;
  return <AppShell title="Admin dashboard" subtitle="Monitor tenant services and find work that needs attention."
    actions={<Button variant="secondary" loading={dashboard.refreshing} onClick={() => { dashboard.refresh(); failures.refresh(); report.refresh(); }}>Refresh</Button>}>
    <div className="admin-stack">
      <div className="ui-actions">
        <AdminLink href="/admin/tenants">Manage tenants</AdminLink><AdminLink href="/admin/jobs">View jobs</AdminLink>
        <AdminLink href="/admin/backups">Manage backups</AdminLink><AdminLink href="/admin/features">Manage features</AdminLink>
      </div>
      <Resource resource={dashboard}>{({ tenants, jobs, health }) => {
        const backupAvailable = health.backups_enabled && health.backup_health_available;
        return <>
          <div className="admin-grid">
            <StatCard label="Tenants" icon="user" href="/admin/tenants" value={tenants.total}
              detail={`${tenants.active} active · ${tenants.suspended} suspended · ${tenants.provisioning} provisioning`} />
            <StatCard label="Jobs in progress" icon="activity" href="/admin/jobs" value={jobs.pending + jobs.running}
              detail={`${jobs.pending} pending · ${jobs.running} running · ${jobs.failed ?? 0} failed${dead ? ` · ${dead} exhausted retries in recent jobs` : ""}`} />
            <StatCard label="Backup alerts" icon="archive" href="/admin/backups"
              value={backupAvailable ? health.backup_alerts.missing + health.backup_alerts.failed : "—"}
              detail={backupAvailable ? `${health.backup_alerts.missing} missing · ${health.backup_alerts.failed} failed` : health.backups_enabled ? "Unavailable" : "Backups disabled"} />
            <StatCard label="Mail server" icon="mail" href="/admin/health" value={<HealthPill value={health.mail?.status} />}
              detail={[health.mail?.backend, health.mail?.version].filter(Boolean).join(" · ") || "Mail service status"} />
          </div>
          <Updated resource={dashboard} />
          <AdminSection title="System health" actions={<AdminLink href="/admin/health">Operations health</AdminLink>}>
            <KeyValue items={[
              ["Database", <><HealthPill value={health.database} /> {!health.database && "Check database connectivity in Operations health."}</>],
              ["Mail service", <><HealthPill value={health.mail?.status} /> {["degraded", "down"].includes(healthState(health.mail?.status)) && "Check the agent and mail service configuration."}</>],
              ["Tenant backups", <><HealthPill value={!health.backups_enabled ? "disabled" : backupAvailable && !health.backup_alerts.failed && !health.backup_alerts.missing ? "ok" : "degraded"} /> {backupAvailable && (health.backup_alerts.failed + health.backup_alerts.missing > 0) && <Link href="/admin/backups">Review affected tenants</Link>}</>],
            ]} />
            {health.mail?.webmail_url && <p><a href={health.mail.webmail_url}>Webmail</a></p>}
            {Object.entries(health.mail?.checks ?? {}).filter(([, value]) => value !== "ok").map(([check, detail]) => <p key={check}>{words(check)} · {detail}</p>)}
          </AdminSection>
        </>;
      }}</Resource>
      <div className="admin-columns">
        <AdminSection title="Recent failures" id="recent-failures">
          <Resource resource={failures}>{({ jobs = [] }) => <Table columns={["Job", "Type", "Error"]} empty="No recent failures"
            rows={(jobs ?? []).map(jobIdentity).filter((job) => ["dead", "failed"].includes(job.status)).slice(0, 5).map((job) =>
              [job.id, <Link href={`/admin/jobs?job=${job.id}#job-${job.id}`}>#{job.id}</Link>, words(job.type), humanizeJobResult(job.result).summary ?? "See job details"])} />}</Resource>
        </AdminSection>
        <AdminSection title="Security posture" actions={<AdminLink href="/admin/security">Security report</AdminLink>}>
          <Resource resource={report}>{({ summary, tenants = [] }) => <>
            <p><strong>{summary.total ? `${summary.avg_score}/100 · Grade ${summary.avg_grade}` : "No tenants scored"}</strong></p>
            <p className="ui-hint">Average of the primary account scores for {summary.total} tenants. Scores cover sign-in protection, recovery and SSH access.</p>
            <Table columns={["At-risk tenant", "Grade", "Next step"]} empty="No tenants with grade D or F"
              rows={(tenants ?? []).filter((tenant) => ["D", "F"].includes(tenant.grade)).map((tenant) =>
                [tenant.tenant_id, tenant.client_name, tenant.grade, <Link href={`/admin/security#tenant-${tenant.tenant_id}`}>Review fixes for {tenant.client_name}</Link>])} />
          </>}</Resource>
        </AdminSection>
      </div>
    </div>
  </AppShell>;
}
