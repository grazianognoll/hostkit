"use client";

import { useState } from "react";
import { useApi } from "../hooks/use-api";
import { api } from "../lib/api";
import { Resource, Table } from "./admin-operations";
import { Button } from "./ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "./ui/card";
import { Dialog, useConfirm } from "./ui/dialog";
import { Alert, StatusPill, useToast } from "./ui/feedback";
import { Field, Select } from "./ui/field";
import { Input } from "./ui/input";

const endpoint = "/api/me/cron";
const runtimeSites = (sites) => (sites ?? []).filter((site) => ["php", "node"].includes(site.Runtime));

export function CronPanel({ adminEndpoint }) {
  const [dialog, setDialog] = useState(null);
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState("");
  const confirm = useConfirm();
  const toast = useToast();
  const list = useApi(adminEndpoint ?? endpoint, { interval: adminEndpoint ? 0 : 5000 });
  const sites = useApi(adminEndpoint ? null : "/api/me/sites");

  async function change(path, method, body, message) {
    setBusy(true);
    setFailure("");
    try {
      await api(path, { method, body });
      toast(message);
      list.refresh();
      return true;
    } catch (error) {
      setFailure(error.message);
      return false;
    } finally {
      setBusy(false);
    }
  }

  async function remove(job) {
    if (await confirm({ title: `Delete cron job #${job.id}?`, body: "This removes the schedule and the last run result.", confirmLabel: "Delete job", danger: true })) {
      await change(`${endpoint}/${job.id}`, "DELETE", undefined, "Cron job deleted.");
    }
  }

  function open(kind, id) {
    setFailure("");
    setDialog({ kind, id });
  }

  return <Card>
    <CardHeader className="admin-section-header">
      <CardTitle>Scheduled jobs</CardTitle>
      {!adminEndpoint && <Button onClick={() => open("Create")} disabled={busy || sites.loading || Boolean(sites.error)}>Create cron job</Button>}
    </CardHeader>
    <CardContent className="admin-stack">
      {!dialog && failure && <Alert tone="danger">{failure}</Alert>}
      {!adminEndpoint && sites.error && <Alert tone="danger">{sites.error.message} <Button variant="secondary" onClick={sites.refresh}>Retry sites</Button></Alert>}
      <Resource resource={list}>{({ items }) => <Table label="Cron jobs"
        columns={["Job", "Site", "Schedule", "Enabled", "Last run", ...(!adminEndpoint ? ["Actions"] : [])]}
        empty="No cron jobs"
        rows={items.map((job) => {
          const running = job.last_status === "running";
          const queued = Boolean(job.requested_at);
          const site = sites.data?.items?.find((item) => item.ID === job.site_id);
          const path = `${endpoint}/${job.id}`;
          return [job.id, `#${job.id}`, job.site_id ? (site?.Name ?? `Site #${job.site_id}`) : "Tenant-wide",
            <><code>{job.schedule}</code> · {job.timezone}</>, job.enabled ? "Enabled" : "Disabled",
            <>{queued ? <StatusPill status="queued" /> : job.last_status ? <StatusPill status={job.last_status} /> : "Never run"}
              {job.last_run_at && <div>{date(job.last_run_at)}</div>}</>,
            ...(!adminEndpoint ? [<div className="ui-actions">
              <Button size="sm" variant="secondary" aria-label={`Edit cron job ${job.id}`} disabled={busy || running} onClick={() => open("Edit", job.id)}>Edit</Button>
              <Button size="sm" variant="secondary" aria-label={`${job.enabled ? "Disable" : "Enable"} cron job ${job.id}`} disabled={busy || running}
                onClick={() => change(path, "PATCH", { enabled: !job.enabled }, job.enabled ? "Cron job disabled." : "Cron job enabled.")}>{job.enabled ? "Disable" : "Enable"}</Button>
              <Button size="sm" variant="secondary" aria-label={`Run now for cron job ${job.id}`} disabled={busy || running || queued || !job.enabled}
                onClick={() => change(`${path}/run`, "POST", undefined, "Cron run queued.")}>Run now</Button>
              <Button size="sm" variant="secondary" aria-label={`View output for cron job ${job.id}`} disabled={!job.last_run_at} onClick={() => open("Output", job.id)}>Output</Button>
              <Button size="sm" variant="danger" aria-label={`Delete cron job ${job.id}`} disabled={busy || running} onClick={() => remove(job)}>Delete</Button>
            </div>] : [])];
        })} />}</Resource>
      {dialog && <CronDialog key={`${dialog.kind}-${dialog.id}`} dialog={dialog} sites={runtimeSites(sites.data?.items)} busy={busy} failure={failure}
        onClose={() => { if (!busy) { setDialog(null); setFailure(""); } }}
        onSave={async (body) => {
          const updating = dialog.kind === "Edit";
          if (await change(updating ? `${endpoint}/${dialog.id}` : endpoint, updating ? "PATCH" : "POST", body, updating ? "Cron job updated." : "Cron job created.")) {
            setDialog(null);
          }
        }} />}
    </CardContent>
  </Card>;
}

function date(seconds) {
  return new Date(seconds * 1000).toLocaleString();
}

function CronDialog({ dialog, sites, busy, failure, onClose, onSave }) {
  const output = dialog.kind === "Output";
  const details = useApi(dialog.id ? `${endpoint}/${dialog.id}` : null, { interval: output ? 5000 : 0 });
  return <Dialog open title={output ? `Last run for cron job #${dialog.id}` : `${dialog.kind} cron job`} onClose={onClose} closeDisabled={busy}>
    <Resource resource={dialog.id ? details : { data: {} }}>{(job) => output ? <div className="admin-stack">
      {job.last_status && <StatusPill status={job.last_status} />}
      {job.last_run_at && <p>{date(job.last_run_at)}{job.last_exit_code != null && ` · Exit code ${job.last_exit_code}`}</p>}
      <pre tabIndex={0} aria-label="Last run output" style={{ whiteSpace: "pre-wrap", overflowWrap: "anywhere", maxHeight: "24rem", overflow: "auto" }}>
        {job.last_output || "No output recorded."}
      </pre>
    </div> : <form className="admin-stack" onSubmit={(event) => {
      event.preventDefault();
      const data = new FormData(event.currentTarget);
      const site = data.get("site");
      void onSave({ site_id: site ? Number(site) : null, schedule: data.get("schedule"), command: data.get("command"),
        timezone: data.get("timezone"), timeout_seconds: Number(data.get("timeout")), enabled: data.has("enabled") });
    }}>
      <Field label="Runtime site" hint="Tenant-wide jobs use the only active PHP or Node site.">
        <Select name="site" defaultValue={job.site_id ?? ""}>
          <option value="">Tenant-wide</option>
          {job.site_id && !sites.some((site) => site.ID === job.site_id) && <option value={job.site_id}>Site #{job.site_id}</option>}
          {sites.map((site) => <option key={site.ID} value={site.ID}>{site.Name}</option>)}
        </Select>
      </Field>
      <Field label="Schedule" hint="Use five cron fields or @hourly, @daily, @weekly or @monthly." required>
        <Input name="schedule" maxLength={128} defaultValue={job.schedule ?? ""} />
      </Field>
      <Field label="Command" hint="Use one line. Site files are mounted at /srv/site." required>
        <Input name="command" maxLength={8192} autoComplete="off" defaultValue={job.command ?? ""} />
      </Field>
      <Field label="Time zone" hint="Use an IANA name such as Europe/Rome." required>
        <Input name="timezone" maxLength={128} defaultValue={job.timezone ?? "UTC"} />
      </Field>
      <Field label="Timeout in seconds" required>
        <Input name="timeout" type="number" min="1" max="3600" defaultValue={job.timeout_seconds ?? 60} />
      </Field>
      <label><input name="enabled" type="checkbox" defaultChecked={job.enabled ?? true} /> Enabled</label>
      {failure && <Alert tone="danger">{failure}</Alert>}
      <div className="ui-actions"><Button type="submit" loading={busy}>Save cron job</Button></div>
    </form>}</Resource>
  </Dialog>;
}
