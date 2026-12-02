"use client";

import { useState } from "react";
import Link from "next/link";
import { StripeInvoices } from "../../../components/stripe-invoices";
import { ApplyStripeCoupon, StripeOffers } from "../../../components/stripe-offers";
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
      <AdminSection title="Filter by tenant">
        <Resource resource={tenants}>{({ tenants }) => <TenantSelect empty="All tenants" tenants={tenants ?? []} value={tenant} onChange={setTenant} />}</Resource>
      </AdminSection>
      {subscriptions.data?.stripe_enabled && <>
        <StripeInvoices key={tenant} path={tenant ? `/api/admin/tenants/${tenant}/billing/invoices` : "/api/admin/billing/invoices"}
          global={!tenant} resync={Boolean(tenant)} />
        {tenant && subscriptions.data.subscriptions?.some((item) => String(item.tenant_id) === tenant && item.provider === "stripe") &&
          <ApplyStripeCoupon key={`apply-${tenant}`} tenant={tenant} />}
        <StripeOffers />
      </>}
      <AdminBilling key={tenant} tenant={tenant} />
    </div>
  </AppShell>;
}
