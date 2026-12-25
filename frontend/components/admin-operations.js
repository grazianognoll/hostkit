"use client";

import { useEffect, useRef, useState } from "react";
import { api } from "../lib/api";
import { tenantIdentity } from "../lib/admin-data.mjs";
import { Alert, Skeleton, useToast } from "./ui/feedback";
import { EmptyState, Table as ScrollTable } from "./ui/data";
import { Field, Select } from "./ui/field";
import { Button } from "./ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "./ui/card";

export function adminRequest(path, options) {
  return api("/api/admin" + path, options);
}

export function useOperation() {
  const toast = useToast();
  const pending = useRef(false);
  const [status, setStatus] = useState("");
  const [busy, setBusy] = useState(false);
  async function run(task) {
    if (pending.current) return;
    pending.current = true;
    setBusy(true);
    setStatus("");
    try {
      const message = await task();
      setStatus(message || "");
      if (typeof message === "string") toast(message);
    } catch (error) {
      setStatus(error.message);
      toast(error.message, "danger");
    } finally {
      pending.current = false;
      setBusy(false);
    }
  }
  return { status, busy, run };
}

export function TenantSelect({ tenants, value, onChange, required, empty = "Select a tenant" }) {
  return <Field label="Customer" required={required}><Select value={value} onChange={(event) => onChange(event.target.value)}>
    <option value="">{empty === "Select a tenant" ? "Select a customer" : empty === "All tenants" ? "All customers" : empty}</option>
    {tenants.map((row) => {
      const { id, name } = tenantIdentity(row);
      return <option key={id} value={id}>{name} (#{id})</option>;
    })}
  </Select></Field>;
}

export function Table({ columns, rows, empty = "No records", label = columns.join(", "), action }) {
  if (!rows.length) return <EmptyState title={empty} action={action} />;
  return <ScrollTable label={label} stackOnMobile>
    <thead><tr>{columns.map((column) => <th scope="col" key={column}>{column}</th>)}</tr></thead>
    <tbody>{rows.map(([key, ...cells]) => <tr id={typeof key === "string" && key.startsWith("job-") ? key : undefined} key={key}>
      {cells.map((cell, index) => <td key={columns[index]} data-label={columns[index]}><div>{cell ?? "—"}</div></td>)}
    </tr>)}</tbody>
  </ScrollTable>;
}

export function AdminSection({ title, children, actions, id }) {
  return <Card id={id}><CardHeader className="admin-section-header"><CardTitle>{title}</CardTitle>{actions}</CardHeader>
    <CardContent className="admin-stack">{children}</CardContent></Card>;
}

export function Resource({ resource, children }) {
  return <>
    {resource.error && <Alert tone="danger">{resource.error.message} <Button size="sm" variant="secondary" onClick={resource.refresh} loading={resource.refreshing}>Retry</Button></Alert>}
    {resource.loading && <Skeleton variant="table" />}
    {resource.data != null && children(resource.data)}
  </>;
}

export function Updated({ resource }) {
  const [now, setNow] = useState(Date.now);
  useEffect(() => {
    const timer = setInterval(() => { if (!document.hidden) setNow(Date.now()); }, 1000);
    return () => clearInterval(timer);
  }, []);
  if (!resource.updatedAt) return null;
  const seconds = Math.max(0, Math.floor((now - resource.updatedAt) / 1000));
  return <p className="ui-hint">
    <span aria-hidden="true">Updated {seconds}s ago</span>
    <span className="sr-only" role="status">Updated at {new Date(resource.updatedAt).toLocaleTimeString()}</span>
  </p>;
}

export function limitLabel(key) {
  const label = key.replaceAll("_", " ").replace(/\bmb\b/g, "MiB").replace(/\butc\b/g, "UTC").replace(/\bpids\b/g, "processes");
  return label.charAt(0).toUpperCase() + label.slice(1);
}
