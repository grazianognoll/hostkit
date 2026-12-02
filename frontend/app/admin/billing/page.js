"use client";

import { useState } from "react";
import Link from "next/link";
import { AppShell } from "../../../components/layout/app-shell";
import { AdminSection, Resource, Table, TenantSelect } from "../../../components/admin-operations";
import { AdminBilling, BillingTime } from "../../../components/admin-billing";
import { StatusPill } from "../../../components/ui/feedback";
import { useApi } from "../../../hooks/use-api";

export default function BillingPage() {
  const tenants = useApi("/api/admin/tenants");
  const subscriptions = useApi("/api/admin/billing/subscriptions");
  const [tenant, setTenant] = useState("");
  return <AppShell title="Billing" subtitle="Monitor subscriptions, tenant usage, and webhook delivery.">
    <div className="admin-stack">
      <AdminSection title="Subscriptions">
        <Resource resource={subscriptions}>{({ subscriptions }) =>
          <Table columns={["Tenant", "Provider", "Status", "Next renewal"]} empty="No subscriptions"
            rows={(subscriptions ?? []).map((item) => [item.tenant_id, <Link href={`/admin/tenants/${item.tenant_id}`}>{item.name}</Link>,
              item.provider === "stripe" ? "Stripe" : item.provider === "manual" ? "Manual" : item.provider, <StatusPill status={item.status || (item.provider === "manual" ? "Manual billing" : undefined)} />, <BillingTime value={item.renewal_at} />])} />}
        </Resource>
      </AdminSection>
      <AdminSection title="Filter usage and deliveries">
        <Resource resource={tenants}>{({ tenants }) => <TenantSelect empty="All tenants" tenants={tenants ?? []} value={tenant} onChange={setTenant} />}</Resource>
      </AdminSection>
      <AdminBilling key={tenant} tenant={tenant} />
    </div>
  </AppShell>;
}
