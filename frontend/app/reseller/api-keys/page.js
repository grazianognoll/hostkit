"use client";

import { AppShell } from "../../../components/layout/app-shell";
import { ResellerKeys } from "../../../components/reseller-console";

export default function ResellerAPIKeysPage() {
  return <AppShell title="API keys" subtitle="Create keys for reseller automation.">
    <ResellerKeys />
  </AppShell>;
}
