"use client";

import { useEffect, useRef } from "react";
import Link from "next/link";
import { AppShell } from "../../../components/layout/app-shell";
import { AdminSection, Resource } from "../../../components/admin-operations";
import { Button } from "../../../components/ui/button";
import { EmptyState, KeyValue } from "../../../components/ui/data";
import { StatusPill } from "../../../components/ui/feedback";
import { useApi } from "../../../hooks/use-api";

const levels = [
  ["At risk", ["D", "F"], "danger"],
  ["Needs attention", ["C"], "warning"],
  ["In good standing", ["A", "B"], "success"],
];

export default function SecurityPage() {
  const report = useApi("/api/admin/security-report");
  const scrolled = useRef(false);
  useEffect(() => {
    if (!report.data || scrolled.current) return;
    const target = document.getElementById(location.hash.slice(1));
    if (target) {
      scrolled.current = true;
      target.scrollIntoView();
    }
  }, [report.data]);
  return <AppShell title="Security report" subtitle="Review primary account protections across tenants."
    actions={<Button variant="secondary" loading={report.refreshing} onClick={report.refresh}>Refresh</Button>}>
    <div className="admin-stack"><Resource resource={report}>{({ summary, tenants }) => <>
      <AdminSection title="Security scores">
        <KeyValue items={[["Average score", summary.total ? `${summary.avg_score}/100 · Grade ${summary.avg_grade}` : "—"],
          ["Tenants scored", summary.total], ["At risk", summary.grade_d_f]]} />
        <p>Scores include MFA, unused recovery codes, SSH key and SFTP settings, and account status. Grades D and F score below 55.</p>
      </AdminSection>
      {!tenants?.length && <EmptyState title="No tenant scores yet" />}
      {levels.map(([label, grades, tone]) => {
        const group = (tenants ?? []).filter((tenant) => grades.includes(tenant.grade));
        return group.length > 0 && <AdminSection key={label} title={label}>
          {group.map((tenant) => <article className="admin-stack admin-report-row" key={tenant.tenant_id} id={`tenant-${tenant.tenant_id}`}>
            <div className="ui-actions"><Link href={`/admin/tenants/${tenant.tenant_id}`}>{tenant.client_name}</Link>
              <span className={`ui-badge tone-${tone}`}>Grade {tenant.grade} · {tenant.score}/100</span><StatusPill status={tenant.status} /></div>
            {tenant.grade !== "A" && tenant.score < 100 && <ul>
              <li>Ask the primary account holder to open Account security, set up a passkey or authenticator, and save unused recovery codes. Enable both sign-in methods where possible.</li>
              <li>In Access settings, add an SSH key and verify it works before turning off SFTP password sign-in.</li>
              <li>Review the account status with the tenant if access is suspended.</li>
            </ul>}
          </article>)}
        </AdminSection>;
      })}
    </>}</Resource></div>
  </AppShell>;
}
