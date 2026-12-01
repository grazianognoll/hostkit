"use client";

import { useEffect, useState } from "react";
import { useParams } from "next/navigation";
import Link from "next/link";
import { AppShell } from "../../../../components/layout/app-shell";
import { adminRequest, Table, useOperation } from "../../../../components/admin-operations";
import { TenantPlan } from "../../../../components/tenant-plan";
import { canRequestRecreation, recreationLabel } from "../../../../components/drift-recreation.mjs";
import { BackupPanel } from "../../../../components/backup-panel";
import { useCsrf } from "../../../../hooks/use-csrf";
import { useJobStatus } from "../../../../hooks/use-job-status";

export default function TenantDetailPage() {
  const { id } = useParams();
  return <TenantDetail key={id} id={id} />;
}

function TenantDetail({ id }) {
  const csrf = useCsrf();
  const job = useJobStatus({ maxAttempts: 120 });
  const operation = useOperation();
  const [detail, setDetail] = useState(null);
  const [plan, setPlan] = useState(null);
  const [showBackups, setShowBackups] = useState(false);
  const path = `/tenants/${encodeURIComponent(id)}`;

  async function load() {
    const [tenant, catalog, assignment, drift, audit] = await Promise.all([
      adminRequest(path), adminRequest("/plans"), adminRequest(path + "/plan"),
      adminRequest(path + "/reconcile?limit=30"), adminRequest(`/audit-logs?tenant_id=${encodeURIComponent(id)}`),
    ]);
    setDetail({ tenant, catalog: catalog.plans, drift: drift.drift || [], audit: (audit.audit_logs || []).slice(0, 15) });
    setPlan(assignment);
  }
  useEffect(() => { operation.run(load); }, [id, job.isTerminal]);

  function change(endpoint, body, headers) {
    operation.run(async () => {
      const result = await adminRequest(endpoint, { method: "POST", csrf, body, headers });
      job.trackJob(result.job_id);
    });
  }

  return <AppShell title={detail?.tenant.ClientName || "Tenant details"}>
    <Link href="/admin/tenants">All tenants</Link>
    <p role="status">{operation.status || job.jobLabel()}</p>
    {detail && <>
      <section className="ui-card">
        <h2>Service status</h2>
        <p>{detail.tenant.Status} · {detail.tenant.SystemID}</p>
        {["provisioning", "active", "suspended"].includes(detail.tenant.Status) && <button className="ui-button"
          disabled={!csrf || operation.busy || Boolean(job.jobId && !job.isTerminal)}
          onClick={() => {
            const suspend = detail.tenant.Status === "active";
            if (suspend && !window.confirm(`Suspend services for ${detail.tenant.ClientName}?`)) return;
            change("/tenants/status", { tenant_id: detail.tenant.ID, status: suspend ? "suspended" : "active" });
          }}>{{
            active: "Suspend services", suspended: "Resume services", provisioning: "Activate services",
          }[detail.tenant.Status]}</button>}
        <button className="ui-button" disabled={operation.busy} onClick={() => operation.run(load)}>Refresh</button>
      </section>
      <TenantPlan tenant={id} data={plan} catalog={detail.catalog} onSaved={load} />
      <section className="ui-card">
        <h2>Recent drift</h2>
        <button className="ui-button" disabled={!csrf || operation.busy || Boolean(job.jobId && !job.isTerminal) ||
            !["active", "suspended"].includes(detail.tenant.Status)}
          onClick={() => change(path + "/reconcile", undefined, { "Idempotency-Key": crypto.randomUUID() })}>Reconcile now</button>
        <Table columns={["Kind", "Resource", "Expected", "Observed", "Detected", "Resolved", "Recreation", "Action"]} rows={detail.drift.map((item) => [
          item.id, item.kind, item.resource, item.expected, item.actual, new Date(item.detected_at).toLocaleString(),
          item.resolved_at ? new Date(item.resolved_at).toLocaleString() : "Open", recreationLabel(item),
          canRequestRecreation(item) && detail.tenant.Status === "active" && <button className="ui-button"
            disabled={!csrf || operation.busy || Boolean(job.jobId && !job.isTerminal)}
            onClick={() => change(path + `/reconcile?drift_id=${item.id}`)}>Recreate now</button>,
        ])} />
      </section>
      <section className="ui-card">
        <h2>Tenant backups</h2>
        <button className="ui-button" onClick={() => setShowBackups(!showBackups)}>{showBackups ? "Hide backups" : "Show backups"}</button>
        {showBackups && <BackupPanel tenantID={detail.tenant.ID} />}
      </section>
      <section className="ui-card">
        <h2>Recent tenant audit</h2>
        <Table columns={["Time", "Actor", "Action", "Target", "Result"]} rows={detail.audit.map((entry) => [
          entry.ID, new Date(entry.CreatedAt).toLocaleString(), entry.ActorRole === "reconciler" ? "reconciler" : entry.ActorID, entry.Action, entry.Target, entry.Result,
        ])} />
      </section>
    </>}
  </AppShell>;
}
