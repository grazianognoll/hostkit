"use client";

import { useState } from "react";
import { AppShell } from "../../../components/layout/app-shell";
import { Resource } from "../../../components/admin-operations";
import { Button } from "../../../components/ui/button";
import { Alert } from "../../../components/ui/feedback";
import { useApi, useMutation } from "../../../hooks/use-api";

const path = "/api/me/notifications/preferences";

function Preferences({ initial }) {
  const [quota, setQuota] = useState(initial.quota);
  const [certificate, setCertificate] = useState(initial.certificate);
  const save = useMutation(path, { method: "PATCH" });

  async function submit(event) {
    event.preventDefault();
    try { await save.mutate({ quota, certificate }); }
    catch { /* The mutation exposes the error. */ }
  }

  return <form className="admin-stack" onSubmit={submit}>
    <fieldset disabled={save.loading}>
      <legend>Optional emails</legend>
      <p><label><input type="checkbox" checked={quota} onChange={(event) => setQuota(event.target.checked)} /> Quota warnings</label></p>
      <p><label><input type="checkbox" checked={certificate} onChange={(event) => setCertificate(event.target.checked)} /> TLS certificate expiry</label></p>
    </fieldset>
    {save.error && <Alert tone="danger">{save.error.message}</Alert>}
    {save.data && save.data.quota === quota && save.data.certificate === certificate && <Alert tone="success">Preferences saved.</Alert>}
    <div><Button type="submit" loading={save.loading}>Save preferences</Button></div>
  </form>;
}

export default function NotificationPreferencesPage() {
  const resource = useApi(path);
  return <AppShell title="Notification preferences" subtitle="Choose optional emails. Security, billing, and service status notices are always enabled.">
    <Resource resource={resource}>{(prefs) => <Preferences initial={prefs} />}</Resource>
  </AppShell>;
}
