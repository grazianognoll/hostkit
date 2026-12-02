"use client";

import { useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { AdminSection, Resource, Table, Updated } from "../../../components/admin-operations";
import { FilterSelect, Pagination, RelativeTime } from "../../../components/admin-fields";
import { AdminBackupPanel } from "../../../components/admin-backups";
import { Button } from "../../../components/ui/button";
import { Dialog } from "../../../components/ui/dialog";
import { Alert, StatusPill } from "../../../components/ui/feedback";
import { useApi } from "../../../hooks/use-api";
import { filterInventory, paginate } from "../../../lib/admin-data.mjs";
import { formatBytes } from "../../../lib/format.mjs";

export default function BackupsPage() {
  const resource = useApi("/api/admin/backups", { interval: 10000 });
  const [tenant, setTenant] = useState(null);
  const [status, setStatus] = useState("");
  const [sort, setSort] = useState("name");
  const [page, setPage] = useState(1);
  return <AppShell title="Tenant backups" subtitle="Check backup coverage and manage snapshots for each tenant."
    actions={<Button variant="secondary" loading={resource.refreshing} onClick={resource.refresh}>Refresh</Button>}>
    <div className="admin-stack">
      <AdminSection title="Backup coverage">
        <Resource resource={resource}>{({ enabled, tenants }) => {
          const rows = tenants ?? [];
          const visible = paginate(filterInventory(rows, { status, sort, dateField: "last_success" }), page, 10);
          return <>
            {!enabled && <Alert>Tenant backups are disabled.</Alert>}
            <div className="admin-filters">
              <FilterSelect label="Backup status" empty="All statuses" value={status} onChange={(value) => { setStatus(value); setPage(1); }} options={[...new Set(rows.map((row) => row.status))]} />
              <FilterSelect label="Sort by" value={sort} onChange={(value) => { setSort(value); setPage(1); }} options={[["name", "Tenant name"], ["recent", "Latest success"]]} />
            </div>
            <Table columns={["Tenant", "Status", "Last success", "Repository storage", "Latest error", "Actions"]}
              empty={rows.length ? "No matching tenants" : "No tenant backups yet"}
              rows={visible.rows.map((row) => [row.tenant_id, row.name, <StatusPill status={row.status} />, <RelativeTime value={row.last_success} />,
                row.storage?.map((item) => <div key={item.target}>{item.target} · {formatBytes(item.repository_bytes)}</div>), row.latest?.error,
                enabled && <Button size="sm" variant="secondary" onClick={() => setTenant(row)}>Manage backups</Button>])} />
            <Pagination {...visible} onPage={setPage} />
            <Updated resource={resource} />
          </>;
        }}</Resource>
      </AdminSection>
      {tenant && <Dialog open title={`${tenant.name} backups`} className="admin-backup-dialog" onClose={() => setTenant(null)}>
        <AdminBackupPanel tenant={tenant.tenant_id} />
      </Dialog>}
    </div>
  </AppShell>;
}
