"use client";

import "../../styles/admin.css";
import { useSession } from "../../hooks/use-session";
import { AppShell } from "../../components/layout/app-shell";
import { AdminLink } from "../../components/admin-fields";
import { Alert } from "../../components/ui/feedback";

export default function AdminLayout({ children }) {
  const { role, impersonating } = useSession();
  if (role !== "admin" || impersonating) return <AppShell title="Administrator access required"
    actions={<AdminLink href="/">Open your overview</AdminLink>}>
    <Alert tone="danger">Sign in with an administrator account to use this section.</Alert>
  </AppShell>;
  return children;
}
