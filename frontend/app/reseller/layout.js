"use client";

import { useSession } from "../../hooks/use-session";
import { AppShell } from "../../components/layout/app-shell";
import { Alert } from "../../components/ui/feedback";
import Link from "next/link";

export default function ResellerLayout({ children }) {
  const { role } = useSession();
  if (role !== "reseller") return <AppShell title="Reseller access required"
    actions={<Link href="/">Open your overview</Link>}>
    <Alert tone="danger">Sign in with a reseller account to use this section.</Alert>
  </AppShell>;
  return children;
}
