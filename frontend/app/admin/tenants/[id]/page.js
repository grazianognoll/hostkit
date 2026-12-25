"use client";

import { useEffect, useState } from "react";
import { useParams } from "next/navigation";
import Link from "next/link";
import { AppShell } from "../../../../components/layout/app-shell";
import { AdminSection, Resource, useOperation } from "../../../../components/admin-operations";
import { AdminLink } from "../../../../components/admin-fields";
import { MigrateTenant } from "../../migrations/page";
import { AdminTenantDeletion } from "../../../../components/admin-tenant-deletion";
import { AdminTenantPlan } from "../../../../components/admin-tenant-plan";
import { AdminBackupPanel } from "../../../../components/admin-backups";
import { AdminFeatures } from "../../../../components/admin-features";
import { AdminBilling } from "../../../../components/admin-billing";
import { AuditViewer, DriftTable, ReconcileButton } from "../../../../components/admin-activity";
import { CronPanel } from "../../../../components/cron-panel";
import { Button } from "../../../../components/ui/button";
import { Disclosure, KeyValue } from "../../../../components/ui/data";
import { useConfirm } from "../../../../components/ui/dialog";
import { Field, Select } from "../../../../components/ui/field";
import { Alert, StatusPill } from "../../../../components/ui/feedback";
import { Tabs } from "../../../../components/ui/tabs";
import { useApi, useMutation } from "../../../../hooks/use-api";
import { storeCsrf } from "../../../../lib/api";
import { provisionedUser, tenantIdentity } from "../../../../lib/admin-data.mjs";

const terminal = new Set(["succeeded", "failed", "dead", "canceled"]);

export default function TenantDetailPage() {
  const { id } = useParams();
  return <TenantDetail key={id} id={encodeURIComponent(id)} />;
}

function TenantDetail({ id }) {
  const base = `/api/admin/tenants/${id}`;
  const tenant = useApi(base, { interval: 5000 });
  const plans = useApi("/api/admin/plans");
  const drift = useApi(`${base}/reconcile?limit=30`);
  const audit = useApi(`/api/admin/audit-logs?tenant_id=${id}`);
  const [jobId, setJob] = useState(null);
  const job = useApi(jobId ? `/api/admin/jobs/${jobId}` : null, { interval: 5000 });
  const jobStatus = job.data?.Status ?? job.data?.status;
  const finished = terminal.has(jobStatus);
  const busy = Boolean(jobId && !finished);
  const title = tenant.data ? tenantIdentity(tenant.data).name : "Customer details";

  useEffect(() => {
    if (finished) { tenant.refresh(); drift.refresh(); audit.refresh(); }
  }, [finished, tenant.refresh, drift.refresh, audit.refresh]);

  return <AppShell title={title} subtitle="Manage services, plan, backups, and account settings for this customer."
    actions={<AdminLink href="/admin/tenants">All customers</AdminLink>}>
    <div className="admin-stack">
      {tenant.data && ["provisioning"].includes(tenantIdentity(tenant.data).status) &&
        <Alert tone="info">Setting up this customer. This page updates automatically.</Alert>}
      {jobId && <Resource resource={job}>{() => <Alert tone={["failed", "dead"].includes(jobStatus) ? "danger" : "info"}>
        Customer operation in progress <StatusPill status={jobStatus} />
      </Alert>}</Resource>}
      <Resource resource={tenant}>{(details) => {
        const identity = tenantIdentity(details);
        const user = provisionedUser(audit.data?.audit_logs ?? [], identity.id);
        return <Tabs label="Customer details" tabs={[
          { label: "Overview", content: <Overview tenant={details} user={user} busy={busy} onQueued={setJob} /> },
          { label: "Plan & limits", content: <div className="admin-stack"><AdminTenantPlan tenant={id} plans={plans} /><AdminFeatures tenant={id} /></div> },
          { label: "Backups", content: <AdminBackupPanel tenant={id} /> },
          { label: "Billing", content: <AdminBilling tenant={id} /> },
          { label: "Settings", content: <div className="admin-stack">
            <AssignServer tenant={details} />
            <AdminTenantDeletion base={base} status={identity.status} onChange={tenant.refresh} />
          </div> },
          { label: "More", content: <div className="admin-stack">
            <CronPanel adminEndpoint={`${base}/cron`} />
            <AdminSection title="Out-of-sync resources" actions={<ReconcileButton tenant={id}
              disabled={busy || !["active", "suspended"].includes(identity.status)} onQueued={setJob} />}>
              <Resource resource={drift}>{({ drift }) => <DriftTable items={drift ?? []} showResolved disabled={busy || identity.status !== "active"} onQueued={setJob} />}</Resource>
            </AdminSection>
            <AuditViewer resource={audit} tenant={id} />
          </div> },
        ]} />;
      }}</Resource>
    </div>
  </AppShell>;
}

function AssignServer({ tenant }) {
  const mutation = useMutation("/api/admin/tenants/assign-agent");
  const agents = useApi("/api/admin/agents");
  const operation = useOperation();
  const [agent, setAgent] = useState(String(tenant.AgentID ?? tenant.agent_id ?? ""));
  return <AdminSection title="Server">
    <form onSubmit={(event) => {
      event.preventDefault();
      operation.run(async () => {
        await mutation.mutate({ tenant_id: tenantIdentity(tenant).id, agent_id: agent ? Number(agent) : null });
        return "Customer assigned to server.";
      });
    }}>
      <Field label="Hosting server"><Select value={agent} onChange={(event) => setAgent(event.target.value)}>
        <option value="">Default server</option>
        {(agents.data?.agents ?? []).filter((item) => (item.state || "enabled") === "enabled").map((item) =>
          <option key={item.id} value={item.id}>{item.name}</option>)}
      </Select></Field>
      <Button type="submit" loading={operation.busy}>Save server</Button>
    </form>
  </AdminSection>;
}

function Overview({ tenant, user, busy, onQueued }) {
  const { id, name, account, status } = tenantIdentity(tenant);
  const operation = useOperation();
  const confirm = useConfirm();
  const statusMutation = useMutation("/api/admin/tenants/status");
  const impersonation = useMutation("/api/admin/impersonation/start");
  const agents = useApi("/api/admin/agents");
  const [migrateOpen, setMigrateOpen] = useState(false);
  const suspend = status === "active";
  const action = { active: "Suspend services", suspended: "Resume services", provisioning: "Activate services" }[status];
  async function change() {
    if (!(await confirm({ title: `${action} for ${name}?`, confirmLabel: action, danger: suspend,
      typeToConfirm: suspend ? name : undefined,
      body: suspend ? "This queues a stop for hosting services. The customer’s hosted resources may be unavailable until you resume services." :
        "This queues activation for the customer’s hosting services." }))) return;
    operation.run(async () => {
      const data = await statusMutation.mutate({ tenant_id: id, status: suspend ? "suspended" : "active" });
      onQueued(data.job_id);
      return "Service change queued.";
    });
  }
  async function viewAsTenant() {
    if (!(await confirm({ title: `View HostKit as ${name}?`, confirmLabel: "Start impersonation", typeToConfirm: name,
      body: "This opens the panel as the client account created for this customer. HostKit records your actions in the audit log." }))) return;
    operation.run(async () => {
      const result = await impersonation.mutate({ target_user_id: user });
      storeCsrf(result.csrf_token);
      window.location.assign("/");
    });
  }
  return <AdminSection title="Service status">
    <KeyValue items={[["Status", <StatusPill status={status} />], ["Customer ID", id]]} />
    <Disclosure summary="Details">
      <KeyValue items={[["System account", <code>{tenant.SystemID || account || "—"}</code>],
        ["Placement", tenant.placement ? `${tenant.placement.WebNodeID ?? tenant.placement.web_node_id ?? "local"} · generation ${tenant.placement.Generation ?? tenant.placement.generation ?? 1}` : "Local server"]]} />
    </Disclosure>
    <div className="ui-actions">
      {action && <Button variant={suspend ? "danger" : "primary"} onClick={change} loading={statusMutation.loading}
        disabled={busy || impersonation.loading} disabledReason="Wait for the current customer operation to finish.">{action}</Button>}
      <Button variant="secondary" onClick={viewAsTenant} loading={impersonation.loading} disabled={!user || !action || operation.busy}
        disabledReason={!user ? "The customer audit log must identify the provisioned client account." : "Wait for the current request."}>View as customer</Button>
      <Button variant="secondary" onClick={() => setMigrateOpen(true)}>Move to another server</Button>
    </div>
    {migrateOpen && <MigrateTenant tenants={[{ ID: id, ClientName: name }]} agents={agents.data?.agents ?? []} tenantId={id} close={() => setMigrateOpen(false)} />}
    <Disclosure summary="Account security guidance">
      <p>Ask the account holder to set up MFA and recovery codes in Account security. In File access, they can add an SSH key and test it before switching to key-only SFTP.</p>
    </Disclosure>
  </AdminSection>;
}
