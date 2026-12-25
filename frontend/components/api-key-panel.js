"use client";

import { useEffect, useRef, useState } from "react";
import { useApi } from "../hooks/use-api";
import { useSession } from "../hooks/use-session";
import { api } from "../lib/api";
import { keyPresets, parseCIDRs, presetScopes, scopeGroups } from "../lib/api-keys.mjs";
import { ConnectAgent } from "./connect-agent";
import { AppShell } from "./layout/app-shell";
import { Button } from "./ui/button";
import { Card, CardContent } from "./ui/card";
import { Disclosure, EmptyState, Table } from "./ui/data";
import { Dialog, useConfirm } from "./ui/dialog";
import { Alert, Skeleton, StatusPill, useToast } from "./ui/feedback";
import { Field, Select } from "./ui/field";
import { Input } from "./ui/input";
import { CopyButton, PasswordInput } from "./ui/password-input";
import { Textarea } from "./ui/textarea";

const ownPath = "/api/me/api-keys";
const adminPath = "/api/admin/api-keys";
const docs = "https://github.com/grazianognoll/hostkit/blob/main/docs/API-KEYS.md";

function formatDate(value, withTime = false) {
  if (!value) return "—";
  return new Date(value).toLocaleString(undefined, {
    dateStyle: "medium", ...(withTime ? { timeStyle: "short" } : {}),
  });
}

function CreateKeyDialog({ config, admin, onClose, onCreated }) {
  const [scopes, setScopes] = useState(admin ? ["admin:read"] : ["read"]);
  const [password, setPassword] = useState("");
  const [secret, setSecret] = useState("");
  const [saved, setSaved] = useState(false);
  const [error, setError] = useState("");
  const [cidrError, setCIDRError] = useState("");
  const [pending, setPending] = useState(false);
  const submitted = useRef(false);
  const secretField = useRef(null);
  const shown = config.available_scopes || [];
  useEffect(() => { if (secret) secretField.current?.focus(); }, [secret]);

  const locked = pending || Boolean(secret && !saved);
  function close() {
    if (!submitted.current && !locked) onClose();
  }

  async function create(event) {
    event.preventDefault();
    if (submitted.current || !scopes.length) return;
    const fields = new FormData(event.currentTarget);
    const cidrs = parseCIDRs(String(fields.get("allowlist") || ""));
    setCIDRError(cidrs.error || "");
    if (cidrs.error) return;
    setError("");
    setPending(true);
    submitted.current = true;
    const expiry = fields.get("expiry");
    try {
      const result = await api(ownPath, {
        method: "POST",
        body: {
          name: String(fields.get("name")).trim(),
          scopes,
          expires_in_days: expiry === "never" ? expiry : Number(expiry),
          ip_allowlist: cidrs.entries,
          rate_limit_per_minute: Number(fields.get("rate")),
          current_password: password,
        },
      });
      setSecret(result.secret);
      onCreated();
    } catch (problem) {
      setError(problem.message);
    } finally {
      setPassword("");
      setPending(false);
      submitted.current = false;
    }
  }

  return <Dialog open title={secret ? "Save your API key" : "Create API key"} onClose={close} closeDisabled={locked}>
    {secret ? <div className="api-key-form">
      <Alert tone="warning">Copy this key to a secret manager. It is shown only once.</Alert>
      <Field label="API key"><Input readOnly value={secret} ref={secretField} /></Field>
      <div className="ui-actions"><CopyButton value={secret} label="Copy API key" /></div>
      <Field label={admin ? "Example for an admin read key" : "Example for a key with read access"}>
        <Input readOnly value={`curl -H "Authorization: Bearer YOUR_API_KEY" https://panel.example${admin ? "/api/admin/health" : "/api/me/sites"}`} />
      </Field>
      <label className="api-key-option">
        <input type="checkbox" required checked={saved} onChange={(event) => setSaved(event.target.checked)} />
        <span>I have stored this key</span>
      </label>
      <div className="ui-actions"><Button disabled={!saved} onClick={close}>Done</Button></div>
    </div> : <form className="api-key-form" onSubmit={create}>
      {error && <Alert tone="danger">{error}</Alert>}
      <Field label="Name" required><Input name="name" maxLength={100} data-initial-focus /></Field>
      {!admin && <div className="ui-actions" aria-label="Scope presets" role="group">
        {keyPresets.map(([name, values]) => <Button key={name} variant="secondary" size="sm"
          onClick={() => setScopes(presetScopes(values, shown))}>{name}</Button>)}
      </div>}
      {scopeGroups.map(([name, items]) => {
        const available = items.filter(([scope]) => shown.includes(scope));
        return available.length > 0 && <fieldset className="api-key-scopes" key={name}>
          <legend>{name}</legend>
          {available.map(([scope, label, hint]) => <label className="api-key-option" key={scope}>
            <input type="checkbox" checked={scopes.includes(scope)} onChange={(event) => {
              setScopes(event.target.checked ? [...scopes, scope] : scopes.filter((value) => value !== scope));
            }} />
            <span>{label}<span className="ui-hint">{hint}</span></span>
          </label>)}
        </fieldset>;
      })}
      <Field label="Expires after" required><Select name="expiry" defaultValue="90">
        <option value="7">7 days</option><option value="30">30 days</option>
        <option value="90">90 days</option><option value="365">365 days</option>
        {config.allow_non_expiring && <option value="never">Never</option>}
      </Select></Field>
      <Disclosure summary="Advanced">
        <Field label="Allowed IP ranges" hint="Optional. Enter one IPv4 or IPv6 CIDR per line." error={cidrError}>
          <Textarea name="allowlist" rows={3} onChange={() => setCIDRError("")} />
        </Field>
        <Field label="Requests per minute" required>
          <Input name="rate" type="number" min={1} max={config.max_rate_per_minute} defaultValue={60} />
        </Field>
      </Disclosure>
      <Field label="Current password" required>
        <PasswordInput value={password} onChange={(event) => setPassword(event.target.value)} autoComplete="current-password" />
      </Field>
      <div className="ui-actions">
        <Button variant="secondary" disabled={pending} onClick={close}>Cancel</Button>
        <Button type="submit" loading={pending} disabled={!scopes.length}>Create key</Button>
      </div>
    </form>}
  </Dialog>;
}

function KeyTable({ items, admin, pending, revoke }) {
  return <Table label="API keys" stackOnMobile>
    <thead><tr>
      <th scope="col">Name and prefix</th>{admin && <th scope="col">Owner</th>}<th scope="col">Scopes</th>
      <th scope="col">Status</th><th scope="col">Created</th><th scope="col">Last used</th>
      <th scope="col">Expires</th><th scope="col">Actions</th>
    </tr></thead>
    <tbody>{items.map((item) => <tr key={item.id}>
      <td data-label="Name and prefix"><strong>{item.name}</strong><br /><code>hk_live_{item.prefix}…</code></td>
      {admin && <td data-label="Owner">{item.tenant_id ? `Tenant #${item.tenant_id}` : `Admin user #${item.user_id}`}</td>}
      <td data-label="Scopes"><div className="ui-actions">{item.scopes.map((scope) =>
        <span key={scope} className="ui-badge tone-neutral">{scope}</span>)}</div></td>
      <td data-label="Status"><StatusPill status={item.status} /></td>
      <td data-label="Created">{formatDate(item.created_at)}</td>
      <td data-label="Last used">{item.last_used_at ? formatDate(item.last_used_at, true) : "Never"}
        {item.last_used_ip && <><br /><code>{item.last_used_ip}</code></>}</td>
      <td data-label="Expires">{item.expires_at ? formatDate(item.expires_at) : "Never"}</td>
      <td data-label="Actions">{item.status === "active" && <Button variant="secondary" size="sm"
        disabled={pending} onClick={() => revoke(item)} aria-label={`Revoke ${item.name}`}>Revoke</Button>}</td>
    </tr>)}</tbody>
  </Table>;
}

export function APIKeyPanel({ admin = false }) {
  const { impersonating } = useSession();
  const path = admin ? adminPath : ownPath;
  const request = useApi(impersonating ? null : path);
  const confirm = useConfirm();
  const toast = useToast();
  const [showCreate, setShowCreate] = useState(false);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState("");
  const items = request.data?.items || [];

  async function revoke(item) {
    const all = !item;
    if (!await confirm({
      title: all ? "Revoke all API keys" : `Revoke ${item.name}?`,
      body: <p>{all ? "Every key for this account will stop working immediately." : "Any integration using this key will lose access immediately."}</p>,
      confirmLabel: all ? "Revoke all keys" : "Revoke key",
      typeToConfirm: all ? "REVOKE ALL" : undefined,
      danger: true,
    })) return;
    setPending(true);
    setError("");
    try {
      await api(all ? ownPath + "/revoke-all" : `${path}/${item.id}`, { method: all ? "POST" : "DELETE" });
      await request.refresh();
      toast(all ? "API keys revoked." : "API key revoked.");
    } catch (problem) {
      setError(problem.message);
    } finally {
      setPending(false);
    }
  }

  return <AppShell title={admin ? "Admin API keys" : "API keys"}
    subtitle={admin ? "Create an admin key or review and revoke keys across the panel." : "Give an automation or integration scoped access to your hosting account."}
    actions={request.data?.enabled && <Button onClick={() => setShowCreate(true)}>Create API key</Button>}>
    {impersonating && <Alert tone="warning">Manage keys from a direct account session.</Alert>}
    {request.loading && <Skeleton label="Loading API keys" />}
    {request.error && <Alert tone="danger">{request.error.message} <Button variant="secondary" onClick={request.refresh}>Try again</Button></Alert>}
    {error && <Alert tone="danger">{error}</Alert>}
    {request.data && <>
      {!request.data.enabled && <Alert tone="warning">API key creation is unavailable on this panel.</Alert>}
      <Card><CardContent>
        {items.length ? <KeyTable items={items} admin={admin} pending={pending} revoke={revoke} />
          : <EmptyState icon="key" title="No API keys" text="API keys let scripts and agents use the hosting API with the permissions you choose."
            action={<a href={docs}>Read the API key guide</a>} />}
      </CardContent></Card>
      {!admin && items.some((item) => item.status === "active") && <div className="ui-actions">
        <Button variant="danger" disabled={pending} onClick={() => revoke()}>Revoke all keys</Button>
      </div>}
    </>}
    {!admin && request.data?.enabled && !impersonating && <ConnectAgent />}
    {showCreate && request.data && <CreateKeyDialog admin={admin} config={request.data}
      onClose={() => setShowCreate(false)} onCreated={request.refresh} />}
  </AppShell>;
}
