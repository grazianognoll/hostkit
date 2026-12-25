"use client";

import { AppShell } from "../../components/layout/app-shell";
import { ResellerHome } from "../../components/reseller-console";

export default function ResellerConsolePage() {
  return <AppShell title="Home" subtitle="See customers, capacity, and payouts.">
    <ResellerHome />
  </AppShell>;
}
