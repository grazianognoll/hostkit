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

const phpFields = [
  ["memory_limit", "PHP memory limit (MiB)", "Per worker. The site memory budget also limits the total across workers."],
  ["max_execution_time", "Execution time (seconds)", "1–300"],
  ["max_input_time", "Input time (seconds)", "1–300"],
  ["max_input_vars", "Input variables", "1–10,000"],
  ["post_max_size", "POST limit (MiB)", "Up to 256 and capped by the site memory budget."],
  ["upload_max_filesize", "Upload limit (MiB)", "At most the POST limit."],
  ["display_errors", "Display errors", "On can expose sensitive application details to visitors.", ["off", "on"]],
  ["error_reporting", "Error reporting", undefined, ["production", "all", "fatal"]],
  ["date.timezone", "Timezone", "IANA name, for example Europe/Rome."],
  ["opcache.enable", "Enable OPcache", "Requires the opcache extension.", ["off", "on"]],
  ["opcache.memory_consumption", "OPcache memory (MiB)", "8–256. Counts against the site memory budget."],
  ["session.gc_maxlifetime", "Session lifetime (seconds)", "60–86,400"],
  ["short_open_tag", "Short opening tags", undefined, ["off", "on"]],
  ["output_buffering", "Output buffering (bytes)", "0 disables buffering. Maximum 65,536."],
  ["pm.max_children", "Maximum FPM workers", "1–64, subject to the site runtime budget."],
  ["pm.max_requests", "Requests per worker", "1–10,000"],
];

const phpExtensions = "intl gd zip exif imagick redis bcmath soap mysqli pdo_mysql pdo_pgsql opcache".split(" ");

export function SitePHP({ base, active, onSaved }) {
  const path = base + "/php";
  const request = useApi(active ? path : null);
  const operation = useCustomerOperation(() => {
    request.refresh();
    onSaved();
  });
  return <div className="customer-stack">
    {operation.feedback}
    <Query request={request}>{request.data && <PHPForm key={JSON.stringify(request.data)} data={request.data}
      onSave={(body) => operation.run(path, { method: "PATCH", body, message: "PHP settings saved" })} busy={operation.busy} />}</Query>
  </div>;
}

function PHPForm({ data, onSave, busy }) {
  const [version, setVersion] = useState(data.runtime_version);
  const [settings, setSettings] = useState(data.settings);
  const selected = (settings.extensions || "").split(",");
  function change(key, value) {
    setSettings((current) => ({ ...current, [key]: value || null }));
  }
  const changed = Object.fromEntries(Object.entries(settings).filter(([key, value]) => value !== (data.settings[key] ?? null)));
  return <form className="customer-form" onSubmit={(event) => {
    event.preventDefault();
    onSave({ ...(version !== data.runtime_version && { runtime_version: version }), settings: changed });
  }}>
    <p>Blank settings use defaults. Applying changes can briefly interrupt a running site.</p>
    <Field label="PHP version"><Select value={version} onChange={(event) => setVersion(event.target.value)}>
      {["8.2", "8.3", "8.4"].map((item) => <option key={item}>{item}</option>)}
    </Select></Field>
    {phpFields.map(([key, label, hint, options]) => <Field key={key} label={label} hint={hint}>{options
      ? <Select value={settings[key] ?? ""} onChange={(event) => change(key, event.target.value)}>
        <option value="">Default</option>{options.map((option) => <option key={option}>{option}</option>)}
      </Select>
      : <Input value={settings[key] ?? ""} maxLength={64} onChange={(event) => change(key, event.target.value)} />
    }</Field>)}
    <fieldset className="customer-stack">
      <legend>Optional PHP extensions</legend>
      {phpExtensions.map((extension) => <label key={extension}>
        <input type="checkbox" checked={selected.includes(extension)} onChange={(event) => {
          const next = new Set(selected.filter(Boolean));
          if (event.target.checked) next.add(extension);
          else next.delete(extension);
          change("extensions", phpExtensions.filter((item) => next.has(item)).join(","));
        }} /> {extension}
      </label>)}
    </fieldset>
    <Button type="submit" loading={busy} disabled={version === data.runtime_version && !Object.keys(changed).length}>Save PHP settings</Button>
  </form>;
}

export function SiteLogs({ base, active }) {
  const [wrap, setWrap] = useState(true);
  const [stream, setStream] = useState("access");
  const [tail, setTail] = useState("200");
  const [search, setSearch] = useState("");
  const [filters, setFilters] = useState({});
  const [rangeError, setRangeError] = useState("");
  const query = new URLSearchParams({ tail, stream, ...filters });
  const request = useApi(active ? `${base}/logs?${query}` : null);
  const raw = request.data?.text;
  const text = search && raw ? raw.split("\n").filter((line) => line.includes(search)).join("\n") : raw;

  function applyFilters(event) {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    const next = {};
    for (const key of ["since", "until"]) {
      const value = form.get(key);
      if (!value) continue;
      const time = new Date(value);
      if (!Number.isFinite(time.getTime()) || time.getTime() < 0) {
        setRangeError("Enter a valid date and time.");
        return;
      }
      next[key] = time.toISOString();
    }
    if (next.since && next.until && next.since > next.until) {
      setRangeError("Until must be at or after Since.");
      return;
    }
    const grep = form.get("grep");
    if (new TextEncoder().encode(grep).length > 256) {
      setRangeError("Use up to 256 bytes in the server filter.");
      return;
    }
    if (grep) next.grep = grep;
    setRangeError("");
    setFilters(next);
  }

  function download() {
    const href = URL.createObjectURL(new Blob([text], { type: "text/plain;charset=utf-8" }));
    const link = document.createElement("a");
    link.href = href;
    link.download = `site-${stream}.log`;
    link.click();
    setTimeout(() => URL.revokeObjectURL(href), 1000);
  }
  return <div className="customer-stack">
    <div className="ui-actions">
      <Field label="Lines"><Select value={tail} onChange={(event) => setTail(event.target.value)}>
        <option value="200">200 lines</option><option value="500">500 lines</option><option value="5000">5,000 lines</option>
      </Select></Field>
      <Field label="Stream"><Select value={stream} onChange={(event) => setStream(event.target.value)}>
        <option value="access">Web access</option><option value="error">Web errors</option><option value="php">PHP-FPM errors</option><option value="all">All streams</option>
      </Select></Field>
    </div>
    <form className="customer-form" onSubmit={applyFilters}>
      <Field label="Since (local time)"><Input type="datetime-local" name="since" /></Field>
      <Field label="Until (local time)"><Input type="datetime-local" name="until" /></Field>
      <Field label="Server filter" hint="Case-sensitive literal text."><Input name="grep" maxLength={256} /></Field>
      {rangeError && <div role="alert">{rangeError}</div>}
      <div><Button size="sm" variant="secondary" type="submit">Apply filters</Button></div>
    </form>
    <Field label="Search displayed logs"><Input type="search" value={search} onChange={(event) => setSearch(event.target.value)} /></Field>
    <div className="ui-actions">
      <Button size="sm" variant="secondary" loading={request.refreshing} onClick={request.refresh}>Refresh logs</Button>
      <CopyButton value={text} label="Copy logs" />
      <Button size="sm" variant="secondary" onClick={download} disabled={!text}>Download logs</Button>
      <Field label="Wrap lines"><Switch checked={wrap} onChange={setWrap} /></Field>
    </div>
    <Query request={request} errorMessage={request.error?.status === 429 ? "Too many log reads. Wait a few seconds and try again." : undefined}>
      {text ? <pre role="region" aria-label="Site logs" tabIndex={0} className={`customer-site-logs${wrap ? " customer-site-logs--wrap" : ""}`}>{text}</pre>
        : <p>No log lines for this selection.</p>}
      <Updated request={request} />
    </Query>
  </div>;
}
