"use client";

import { useEffect, useState } from "react";
import { AdminSection, Resource } from "./admin-operations";
import { Button } from "./ui/button";
import { Disclosure } from "./ui/data";
import { Alert, StatusPill } from "./ui/feedback";
import { Field, Select } from "./ui/field";
import { Input } from "./ui/input";
import { useApi, useMutation } from "../hooks/use-api";

export function AdminTenantDeletion({ base, status, onChange }) {
  const [opened, setOpened] = useState(false);
  const [typed, setTyped] = useState("");
  const [backupChoice, setBackupChoice] = useState("keep");
  const tracked = ["deleting", "deletion_failed", "deleted"].includes(status);
  const path = `${base}/deletion`;
  const preview = useApi(opened || tracked ? path : null, { interval: status === "deleting" ? 3000 : 0 });
  const mutation = useMutation(path);
  const latestStatus = preview.data?.status;

  useEffect(() => {
    if (latestStatus && latestStatus !== status) onChange();
  }, [latestStatus, status, onChange]);

  async function submit(event, name, backups) {
    event.preventDefault();
    if (typed !== name) return;
    try {
      await mutation.mutate({ confirm: true, name: typed, backups });
      setTyped("");
      preview.refresh();
      onChange();
    } catch {
      // The mutation reports its error in the form.
    }
  }

  return <AdminSection title="Delete customer">
    <p>Deletion suspends hosting and removes customer resources. Review the inventory and backup choice before continuing.</p>
    {!opened && !tracked ? <div><Button variant="secondary" onClick={() => setOpened(true)}>Preview deletion</Button></div> :
      <Resource resource={preview}>{({ name, status, inventory, deletion }) => {
        const retry = status === "deletion_failed";
        const choice = deletion?.backups ?? backupChoice;
        return <>
          {deletion && <div className="admin-stack" aria-live="polite">
            <div>Deletion job #{deletion.job_id} <StatusPill status={status} /></div>
            {deletion.completed?.length > 0 && <ul>{deletion.completed.map((step) => <li key={step}>{step} completed</li>)}</ul>}
            {deletion.backups_expire_at > 0 && <p>Backup expiry scheduled for {new Date(deletion.backups_expire_at * 1000).toLocaleDateString()}.</p>}
          </div>}
          {retry && <Alert tone="danger">Deletion stopped at {deletion?.failed_step}. Resolve the reported step and retry with the original backup choice.</Alert>}
          {inventory && <ul>{Object.entries(inventory).map(([label, entries]) => <li key={label}>
            {entries?.length ? <Disclosure summary={`${label} (${entries.length})`}>
              <ul>{entries.map((item, index) => <li key={`${item}-${index}`}>{item}</li>)}</ul>
            </Disclosure> : <span>{label} (0)</span>}
          </li>)}</ul>}
          {(inventory || retry) && <form className="admin-stack" onSubmit={(event) => submit(event, name, choice)}>
            <Field label="Backups" hint={retry ? "The backup choice is fixed after deletion starts." : "Purge removes snapshots from the configured repositories."}>
              <Select value={choice} disabled={retry} onChange={(event) => setBackupChoice(event.target.value)}>
                <option value="keep">Keep until retention expires</option>
                <option value="purge">Purge backups</option>
              </Select>
            </Field>
            <Field label="Customer name" hint={`Type ${name} exactly to confirm.`} required>
              <Input value={typed} onChange={(event) => setTyped(event.target.value)} autoComplete="off" />
            </Field>
            {mutation.error && <Alert tone="danger">{mutation.error.message}</Alert>}
            <div><Button type="submit" variant="danger" disabled={typed !== name} loading={mutation.loading}>
              {retry ? "Retry deletion" : "Delete customer"}
            </Button></div>
          </form>}
        </>;
      }}</Resource>}
  </AdminSection>;
}
