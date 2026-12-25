"use client";

import Link from "next/link";
import { AppShell } from "../../../components/layout/app-shell";
import { AdminSection, Resource, Table } from "../../../components/admin-operations";
import { HealthPill } from "../../../components/admin-fields";
import { StatCard } from "../../../components/ui/data";
import { useApi } from "../../../hooks/use-api";
import { attentionJobs, healthState, humanizeJobResult, words } from "../../../lib/admin-data.mjs";

const interval = 10000;

export default function DashboardPage() {
  const dashboard = useApi("/api/admin/dashboard", { interval });
  const failures = useApi("/api/admin/jobs", { interval });
  const tenants = useApi("/api/admin/tenants", { interval });
  const backups = useApi("/api/admin/backups", { interval });
  const report = useApi("/api/admin/security-report", { interval });
  const tenantRows = tenants.data?.tenants ?? [];
  const failedJobs = attentionJobs(failures.data?.jobs ?? [], tenantRows);
  return <AppShell title="Admin dashboard" subtitle="See customers, backups, and anything that needs a fix."
    actions={<Link className="ui-button ui-button--primary ui-button--md" href="/admin/tenants?add=1">Add customer</Link>}>
    <div className="admin-stack">
      <Resource resource={dashboard}>{({ tenants: counts, health }) => {
        const backupAvailable = health.backups_enabled && health.backup_health_available;
        const backupAlerts = backupAvailable ? health.backup_alerts.missing + health.backup_alerts.failed : 0;
        const attentionCount = failedJobs.length + backupAlerts;
        const systemOk = healthState(health.database) === "ok" && !["degraded", "down"].includes(healthState(health.mail?.status));
        return <>
          <div className="admin-grid">
            <StatCard label="Customers" icon="user" href="/admin/tenants" value={counts.active}
              detail={`${counts.active} active · ${counts.suspended} suspended`} />
            <StatCard label="Needs attention" icon="warning" href="#needs-attention" value={attentionCount}
              detail={`${failedJobs.length} failed background tasks · ${backupAlerts} backup alerts`} />
            <StatCard label="Backups" icon="archive" href="/admin/backups"
              value={backupAvailable ? (backupAlerts ? "Needs review" : "Healthy") : health.backups_enabled ? "Unavailable" : "Off"}
              detail={backupAvailable ? `${health.backup_alerts.missing} missing · ${health.backup_alerts.failed} failed` : health.backups_enabled ? "Unavailable" : "Backups disabled"} />
            <StatCard label="System status" icon="activity" href="/admin/health" value={systemOk ? "Healthy" : "Check"}
              detail="Open system health for service details" />
          </div>
          <AdminSection title="Needs attention" id="needs-attention">
            <Resource resource={failures}>{() => <Resource resource={tenants}>{() => <Resource resource={backups}>{(backupHealth) => {
              const backupRows = (backupHealth.tenants ?? []).filter((row) => ["missing", "failed"].includes(row.status));
              const atRisk = (report.data?.tenants ?? []).filter((tenant) => ["D", "F"].includes(tenant.grade));
              const rows = [
                ...failedJobs.slice(0, 8).map((job) => [`job-${job.id}`, "Failed background task",
                  <Link href={`/admin/jobs?job=${job.id}#job-${job.id}`}>#{job.id} · {words(job.type)}</Link>,
                  humanizeJobResult(job.result).summary ?? "See details",
                  <Link href={`/admin/jobs?job=${job.id}#job-${job.id}`}>Review task</Link>]),
                ...backupRows.map((row) => [`backup-${row.tenant_id}`, "Backup alert",
                  <Link href="/admin/backups">{row.name}</Link>, words(row.status),
                  <Link href="/admin/backups">Review backups</Link>]),
                ...atRisk.map((tenant) => [`risk-${tenant.tenant_id}`, "At-risk customer",
                  <Link href={`/admin/tenants/${tenant.tenant_id}`}>{tenant.client_name}</Link>, `Grade ${tenant.grade}`,
                  <Link href={`/admin/security#tenant-${tenant.tenant_id}`}>Review security</Link>]),
              ];
              return <Table columns={["Issue", "Item", "Detail", "Fix"]} empty="Nothing needs attention" rows={rows} />;
            }}</Resource>}</Resource>}</Resource>
          </AdminSection>
          {!systemOk && <AdminSection title="System health" actions={<Link href="/admin/health">Open system health</Link>}>
            <p>Database <HealthPill value={health.database} /> · <span>Mail service</span> <HealthPill value={health.mail?.status} /></p>
            {health.mail?.webmail_url && <p><a href={health.mail.webmail_url}>Webmail</a></p>}
          </AdminSection>}
          {systemOk && health.mail?.webmail_url && <p><span>Mail service</span> <HealthPill value={health.mail?.status} /> · <a href={health.mail.webmail_url}>Webmail</a></p>}
          {systemOk && !health.mail?.webmail_url && <p><span>Mail service</span> <HealthPill value={health.mail?.status} /></p>}
          <Resource resource={report}>{({ summary }) =>
            <p>Security posture · <Link href="/admin/security">{summary.total ? `${summary.avg_score}/100 · Grade ${summary.avg_grade}` : "No customers scored"}</Link>
              {summary.grade_d_f ? ` · ${summary.grade_d_f} at risk` : ""}</p>}
          </Resource>
        </>;
      }}</Resource>
    </div>
  </AppShell>;
}
