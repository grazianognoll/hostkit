"use client";

import { useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { AdminSection, Resource, TenantSelect } from "../../../components/admin-operations";
import { AdminFeatures } from "../../../components/admin-features";
import { EmptyState } from "../../../components/ui/data";
import { useApi } from "../../../hooks/use-api";

export default function FeaturesPage() {
  const tenants = useApi("/api/admin/tenants");
  const [tenant, setTenant] = useState("");
  return <AppShell title="Features" subtitle="Manage features and limits for individual tenants.">
    <div className="admin-stack">
      <AdminSection title="Choose a tenant"><Resource resource={tenants}>{({ tenants }) =>
        <TenantSelect tenants={tenants ?? []} value={tenant} onChange={setTenant} />
      }</Resource></AdminSection>
      {tenant ? <AdminFeatures key={tenant} tenant={tenant} /> : <EmptyState title="Select a tenant to manage its features" />}
    </div>
  </AppShell>;
}
