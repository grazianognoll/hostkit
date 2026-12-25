"use client";

import { AppShell } from "../../../components/layout/app-shell";
import { ResellerCustomers } from "../../../components/reseller-console";

export default function ResellerCustomersPage() {
  return <AppShell title="Customers" subtitle="Add and manage customer accounts.">
    <ResellerCustomers />
  </AppShell>;
}
