"use client";

import { AppShell } from "../../../components/layout/app-shell";
import { ResellerBilling } from "../../../components/reseller-console";

export default function ResellerBillingPage() {
  return <AppShell title="Billing & payouts" subtitle="Review usage, wholesale billing, and payouts.">
    <ResellerBilling />
  </AppShell>;
}
