"use client";

import { Table } from "../../../components/ui/data";
import { useEffect, useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { BackupPanel, backupBytes, backupDate, backupRequest } from "../../../components/backup-panel";

export default function AdminBackupsPage() {
  const [overview, setOverview] = useState(null);
  const [tenantID, setTenantID] = useState(null);
  const [error, setError] = useState("");

  useEffect(() => {
    async function refresh() {
      try {
        setOverview(await backupRequest("/api/admin/backups"));
        setError("");
      } catch (err) {
        setError(err.message);
      }
    }
    refresh();
    const interval = setInterval(refresh, 10000);
    return () => clearInterval(interval);
  }, []);

  return (
    <AppShell title="Tenant backups">
      {error && <p role="alert">{error}</p>}
      {overview && !overview.enabled && <p>Tenant backups are disabled.</p>}
      <section className="card">
        <Table label="Tenant backups">
          <thead><tr><th>Tenant</th><th>Backup health</th><th>Last success</th><th>Repository data</th><th>Latest error</th><th>Action</th></tr></thead>
          <tbody>
            {overview?.tenants.map((item) => (
              <tr key={item.tenant_id}>
                <td>{item.name}</td><td>{item.status}</td><td>{backupDate(item.last_success)}</td>
                <td>{item.storage?.map((target) => <div key={target.target}>{target.target} · {backupBytes(target.repository_bytes)}</div>)}</td>
                <td>{item.latest?.error}</td>
                <td>{overview.enabled && <button className="ui-button" onClick={() => setTenantID(item.tenant_id)}>Manage backups</button>}</td>
              </tr>
            ))}
          </tbody>
        </Table>
      </section>
      {tenantID && <><h2>{overview?.tenants.find((tenant) => tenant.tenant_id === tenantID)?.name}</h2><BackupPanel key={tenantID} tenantID={tenantID} /></>}
    </AppShell>
  );
}
