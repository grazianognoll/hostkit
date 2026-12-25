"use client";

import { AppShell } from "../../../components/layout/app-shell";
import { ResellerPlans } from "../../../components/reseller-console";

export default function ResellerPlansPage() {
  return <AppShell title="Plans" subtitle="Create plans with the limits you want to sell.">
    <ResellerPlans />
  </AppShell>;
}
