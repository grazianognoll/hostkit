"use client";

import { useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { AdminSection, Resource, Table } from "../../../components/admin-operations";
import { Button } from "../../../components/ui/button";
import { Alert } from "../../../components/ui/feedback";
import { Field } from "../../../components/ui/field";
import { Input } from "../../../components/ui/input";
import { useApi, useMutation } from "../../../hooks/use-api";

const path = "/api/admin/notifications";

function TestEmail({ refresh }) {
  const [recipient, setRecipient] = useState("");
  const send = useMutation(path);
  async function submit(event) {
    event.preventDefault();
    try { await send.mutate({ recipient }); refresh(); }
    catch { /* The mutation exposes the error. */ }
  }
  return <form onSubmit={submit}>
    <Field label="Test recipient" required>
      <Input type="email" autoComplete="email" value={recipient} onChange={(event) => setRecipient(event.target.value)} />
    </Field>
    {send.error && <Alert tone="danger">{send.error.message}</Alert>}
    {send.data && <Alert tone="success">Test recorded. Check recent deliveries for its status.</Alert>}
    <Button type="submit" loading={send.loading}>Send test email</Button>
  </form>;
}

function NotificationContact() {
  const [username, setUsername] = useState("");
  const [address, setAddress] = useState("");
  const save = useMutation(path + "/contact", { method: "PUT" });
  async function submit(event) {
    event.preventDefault();
    try { await save.mutate({ username, address }); }
    catch { /* The mutation exposes the error. */ }
  }
  return <form onSubmit={submit}>
    <Field label="Account username" required>
      <Input value={username} onChange={(event) => setUsername(event.target.value)} maxLength={254} />
    </Field>
    <Field label="Notification email" hint="Verify ownership out of band before saving. Leave blank to clear the address.">
      <Input type="email" value={address} onChange={(event) => setAddress(event.target.value)} maxLength={254} />
    </Field>
    {save.error && <Alert tone="danger">{save.error.message}</Alert>}
    {save.data && <Alert tone="success">Notification address saved.</Alert>}
    <Button type="submit" loading={save.loading}>Save notification address</Button>
  </form>;
}

export function NotificationsPanel() {
  const resource = useApi(path, { interval: 5000 });
  return <div className="admin-stack">
      <AdminSection title="Recent deliveries" actions={<Button variant="secondary" onClick={resource.refresh}>Refresh</Button>}>
        <Resource resource={resource}>{({ deliveries, smtp_enabled: enabled }) => <>
          {!enabled && <Alert>SMTP is disabled. New notifications are recorded as skipped.</Alert>}
          <Table columns={["Created", "Recipient", "Notification", "Status", "Attempts", "Error"]}
            empty="No delivery records yet"
            rows={deliveries.map((item) => [item.id, new Date(item.created_at * 1000).toLocaleString(), item.recipient || "—",
              item.template.replaceAll("_", " "), item.status, item.attempts, item.error || "—"])} />
        </>}</Resource>
      </AdminSection>
      <AdminSection title="Test delivery"><TestEmail refresh={resource.refresh} /></AdminSection>
      <AdminSection title="Account notification address"><NotificationContact /></AdminSection>
    </div>;
}

export default function AdminNotificationsPage() {
  return <AppShell title="Notification deliveries">
    <NotificationsPanel />
  </AppShell>;
}
