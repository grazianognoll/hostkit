"use client";

import { useState } from "react";
import { AdminSection, Resource, Table } from "../../../components/admin-operations";
import { Button } from "../../../components/ui/button";
import { Alert, StatusPill } from "../../../components/ui/feedback";
import { Select } from "../../../components/ui/field";
import { Textarea } from "../../../components/ui/textarea";
import { Input } from "../../../components/ui/input";
import { useApi, useMutation } from "../../../hooks/use-api";

const endpoint = "/api/admin/cpanel-sources";

export function CPanelSources({ onImport }) {
  const sources = useApi(endpoint);
  const create = useMutation(endpoint);
  const [selected, setSelected] = useState("");
  const source = sources.data?.items?.find((item) => item.id === selected);

  async function save(event) {
    event.preventDefault();
    const form = event.currentTarget;
    const data = new FormData(form);
    const body = Object.fromEntries(data);
    body.allow_private = data.has("allow_private");
    if (body.port) body.port = Number(body.port);
    else delete body.port;
    try {
      const saved = await create.mutate(body);
      form.reset();
      setSelected(saved.id);
      sources.refresh();
    } catch {}
  }

  return <AdminSection title="cPanel API sources">
    <form className="admin-stack" onSubmit={save} autoComplete="off">
      <label>Source name <Input name="id" required maxLength={63} /></label>
      <label>API
        <Select name="kind" defaultValue="whm">
          <option value="whm">WHM API token</option>
          <option value="cpanel">cPanel account API token</option>
        </Select>
      </label>
      <label>Hostname <Input name="host" required maxLength={253} /></label>
      <label>Port <Input name="port" type="number" placeholder="2087 (WHM) or 2083 (cPanel)" min={2083} max={2087} /></label>
      <label>Username <Input name="username" required maxLength={32} /></label>
      <label>API token <Input name="token" required type="password" autoComplete="new-password" maxLength={512} /></label>
      <label>TLS SPKI SHA-256 or certificate PEM <Textarea name="tls_pin" rows={3} maxLength={16384} /></label>
      <label><input type="checkbox" name="allow_private" /> Allow private IP addresses</label>
      {create.error && <Alert tone="danger">{create.error.message}</Alert>}
      <div><Button type="submit" loading={create.loading}>Save source</Button></div>
    </form>
    <Resource resource={sources}>{({ items = [] }) => <label>Saved source
      <Select value={selected} onChange={(event) => setSelected(event.target.value)}>
        <option value="">Choose a source</option>
        {items.map((item) => <option key={item.id} value={item.id}>{item.id} ({item.host})</option>)}
      </Select>
    </label>}</Resource>
    {source && <SourcePulls key={source.id} source={source} onImport={onImport} />}
  </AdminSection>;
}

function SourcePulls({ source, onImport }) {
  const path = `${endpoint}/${encodeURIComponent(source.id)}`;
  const pulls = useApi(`${path}/pulls`, { interval: 5000 });
  const test = useMutation(`${path}/test`);
  const queue = useMutation(`${path}/pulls`);
  const [accounts, setAccounts] = useState([]);
  const isWHM = source.kind === "whm";

  function toggle(user) {
    setAccounts((previous) => previous.includes(user) ? previous.filter((item) => item !== user) : [...previous, user]);
  }

  async function start(event) {
    event.preventDefault();
    const data = new FormData(event.currentTarget);
    try {
      await queue.mutate({ accounts: isWHM ? accounts : [source.username], files_later: isWHM && data.has("files_later") });
      setAccounts([]);
      pulls.refresh();
    } catch {}
  }

  return <div className="admin-stack">
    <div><Button variant="secondary" loading={test.loading} onClick={() => { test.mutate({}).catch(() => {}); }}>
      {isWHM ? "Test and list accounts" : "Test and list backups"}
    </Button></div>
    {test.error && <Alert tone="danger">{test.error.message}</Alert>}
    {isWHM ? <form className="admin-stack" onSubmit={start}>
      {test.data && <Table columns={["Select", "Account", "Domain"]} empty="No accounts returned"
        rows={(test.data.items || []).map((item) => [
          item.user, <input type="checkbox" aria-label={`Select ${item.user}`} checked={accounts.includes(item.user)} onChange={() => toggle(item.user)} />,
          item.user, item.domain || "—",
        ])} />}
      <label><input name="files_later" type="checkbox" /> Transfer home directory files later</label>
      <div><Button type="submit" loading={queue.loading} disabled={accounts.length < 1 || accounts.length > 25}>Queue selected accounts</Button></div>
    </form> : <form className="admin-stack" onSubmit={start}>
      <p>The backup stays on the cPanel server. Use a WHM source for an automated archive transfer.</p>
      {test.data && <Table columns={["Source backup"]} empty="No backups returned"
        rows={(test.data.items || []).map((item, index) => [index, item])} />}
      <div><Button type="submit" loading={queue.loading}>Request backup for {source.username}</Button></div>
    </form>}
    {queue.error && <Alert tone="danger">{queue.error.message}</Alert>}
    <Resource resource={pulls}>{({ items }) => <Table columns={["Account", "Status", "Step", "Action"]} empty="No source pulls"
      rows={items.map((item) => [
        item.job_id, item.account, <StatusPill status={item.status} />, <>{item.phase.replaceAll("_", " ")}{item.detail && <div>{item.detail}</div>}</>,
        item.import_id ? <Button size="sm" variant="secondary" onClick={() => onImport(item.import_id)}>Review plan</Button>
          : item.status === "dead" && item.phase !== "starting" && item.detail !== "could not verify revocation of the temporary WHM SSH key"
            ? <ResumePull path={`${path}/pulls/${item.job_id}/resume`} refresh={pulls.refresh} /> : "—",
      ])} />}</Resource>
  </div>;
}

function ResumePull({ path, refresh }) {
  const resume = useMutation(path);
  return <div>
    <Button size="sm" variant="secondary" loading={resume.loading} onClick={() => resume.mutate({}).then(refresh).catch(() => {})}>Resume pull</Button>
    {resume.error && <Alert tone="danger">{resume.error.message}</Alert>}
  </div>;
}
