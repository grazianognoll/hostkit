"use client";

import { useState } from "react";
import { Query, Rows, Updated, useCustomerOperation } from "./customer-ui";
import { Button } from "./ui/button";
import { Dialog, useConfirm } from "./ui/dialog";
import { Field, Select } from "./ui/field";
import { Input } from "./ui/input";
import { CopyButton } from "./ui/password-input";
import { Switch } from "./ui/switch";
import { useApi } from "../hooks/use-api";
import { formatDate } from "../lib/format.mjs";

export function SiteEnvironment({ base, active }) {
  const path = base + "/env";
  const request = useApi(active ? path : null);
  const operation = useCustomerOperation(request.refresh);
  const confirm = useConfirm();
  const [editing, setEditing] = useState(null);
  async function remove(entry) {
    if (!await confirm({
      title: "Delete environment variable?",
      body: `This removes ${entry.name} from the site environment. Applying the change may briefly interrupt a running site.`,
      confirmLabel: "Delete variable", danger: true,
    })) return;
    await operation.run(`${path}/${encodeURIComponent(entry.name)}`, {
      method: "DELETE", message: "Environment updated",
    });
  }
  return <div className="customer-stack">
    <p>Changes recreate running containers. Draft and stopped sites use the saved values at their next deployment or start.</p>
    {operation.feedback}
    <div><Button onClick={() => setEditing({})}>Add variable</Button></div>
    <Query request={request}>{request.data?.entries?.length ? <Rows label="Environment variables"
      columns={["Name", "Value", "Updated", "Actions"]} rows={request.data.entries.map((entry) => [
        entry.name, <code>{entry.name}</code>, entry.secret ? <span>Secret · <code>{entry.fingerprint}</code></span> : <code>{entry.value}</code>,
        formatDate(entry.updated_at),
        <div className="ui-actions">
          <Button size="sm" variant="secondary" onClick={() => setEditing(entry)}>Edit<span className="sr-only"> {entry.name}</span></Button>
          <Button size="sm" variant="danger" onClick={() => remove(entry)}>Delete<span className="sr-only"> {entry.name}</span></Button>
        </div>,
      ])} /> : <p>No environment variables yet.</p>}</Query>
    {editing && <EnvironmentForm entry={editing} path={path} operation={operation} onClose={() => setEditing(null)} />}
  </div>;
}

function EnvironmentForm({ entry, path, operation, onClose }) {
  const [name, setName] = useState(entry.name || "");
  const [value, setValue] = useState(entry.value || "");
  const [secret, setSecret] = useState(entry.secret ?? true);
  const [replaced, setReplaced] = useState(!entry.secret);
  const validName = /^[A-Z_][A-Z0-9_]{0,127}$/.test(name);
  const validValue = new TextEncoder().encode(value).length <= 8192;
  return <Dialog open title={entry.name ? "Edit environment variable" : "Add environment variable"} onClose={onClose}>
    <form className="customer-form" onSubmit={async (event) => {
      event.preventDefault();
      if (!validName || !validValue || !replaced) return;
      const result = await operation.run(entry.name ? `${path}/${encodeURIComponent(name)}` : path, {
        method: entry.name ? "PATCH" : "POST",
        body: { ...(!entry.name && { name }), value, secret },
        message: "Environment updated",
      });
      if (result) onClose();
    }}>
      <Field label="Variable name" hint="Use uppercase letters, digits, and underscores. Start with a letter or underscore."
        error={name && !validName ? "Enter a valid variable name." : undefined} required>
        <Input data-initial-focus={!entry.name || undefined} value={name} readOnly={Boolean(entry.name)} maxLength={128}
          onChange={(event) => setName(event.target.value)} />
      </Field>
      <Field label="Value" hint={entry.secret ? "Enter the replacement value." : "Use a single line of up to 8 KiB."}
        error={!validValue ? "Use at most 8 KiB." : undefined}>
        <Input data-initial-focus={Boolean(entry.name) || undefined} type={secret ? "password" : "text"} autoComplete="off"
          value={value} onChange={(event) => { setReplaced(true); setValue(event.target.value); }} />
      </Field>
      <Field label="Keep value secret"><Switch checked={secret} onChange={setSecret} /></Field>
      {entry.secret && !replaced && <Button variant="secondary" size="sm" onClick={() => setReplaced(true)}>Use an empty value</Button>}
      {operation.errorFeedback}
      <Button type="submit" loading={operation.busy} disabled={!validName || !validValue || !replaced}>Save variable</Button>
    </form>
  </Dialog>;
}

export function SiteLogs({ base, active }) {
  const [wrap, setWrap] = useState(true);
  const [stream, setStream] = useState("all");
  const [tail, setTail] = useState("200");
  const request = useApi(active ? `${base}/logs?tail=${tail}&stream=${stream}` : null);
  const text = request.data?.text;
  return <div className="customer-stack">
    <div className="ui-actions">
      <Field label="Lines"><Select value={tail} onChange={(event) => setTail(event.target.value)}>
        <option value="200">200 lines</option><option value="500">500 lines</option><option value="5000">5,000 lines</option>
      </Select></Field>
      <Field label="Stream"><Select value={stream} onChange={(event) => setStream(event.target.value)}>
        <option value="all">All streams</option><option value="stdout">Standard output</option><option value="stderr">Standard error</option>
      </Select></Field>
    </div>
    <div className="ui-actions">
      <Button size="sm" variant="secondary" loading={request.refreshing} onClick={request.refresh}>Refresh logs</Button>
      <CopyButton value={text} label="Copy logs" />
      <Field label="Wrap lines"><Switch checked={wrap} onChange={setWrap} /></Field>
    </div>
    <Query request={request} errorMessage={request.error?.status === 429 ? "Too many log reads. Wait a few seconds and try again." : undefined}>
      {text ? <pre role="region" aria-label="Site logs" tabIndex={0} className={`customer-site-logs${wrap ? " customer-site-logs--wrap" : ""}`}>{text}</pre>
        : <p>No log lines for this selection.</p>}
      <Updated request={request} />
    </Query>
  </div>;
}
