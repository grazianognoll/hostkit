"use client";

import { AppShell } from "../../../components/layout/app-shell";
import { ResellerBranding } from "../../../components/reseller-console";

export default function ResellerBrandingPage() {
  return <AppShell title="Branding" subtitle="Set the name, logo, and support details customers see.">
    <ResellerBranding />
  </AppShell>;
}
