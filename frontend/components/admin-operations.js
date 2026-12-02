"use client";

import { useState } from "react";
import { useToast } from "./ui/feedback";
import { Table as ScrollTable } from "./ui/data";

export async function adminRequest(path, { method = "GET", csrf, body, headers = {} } = {}) {
  const response = await fetch((process.env.NEXT_PUBLIC_API_BASE ?? "") + "/api/admin" + path, {
    method, credentials: "include", cache: "no-store",
    headers: { ...headers, ...(csrf && { "X-CSRF-Token": csrf }), ...(body && { "Content-Type": "application/json" }) },
    body: body ? JSON.stringify(body) : undefined,
  });
  if (response.status === 204) return null;
  const result = await response.json().catch(() => ({}));
  if (!response.ok) throw new Error(result.error || `HTTP ${response.status}`);
  return result;
}

export function useOperation() {
  const toast = useToast();
  const [status, setStatus] = useState("");
  const [busy, setBusy] = useState(false);
  async function run(task) {
    setBusy(true);
    setStatus("");
    try {
      const message = await task();
      setStatus(message || "");
      if (typeof message === "string") toast(message);
    } catch (error) {
      setStatus(error.message);
      toast(error.message, "danger");
    }
    finally { setBusy(false); }
  }
  return { status, busy, run };
}

export function TenantSelect({ tenants, value, onChange }) {
  return <label>Tenant <select className="ui-input" value={value} onChange={(event) => onChange(event.target.value)}>
    <option value="">Select a tenant</option>
    {tenants.map((tenant) => <option key={tenant.ID} value={tenant.ID}>{tenant.ClientName} (#{tenant.ID})</option>)}
  </select></label>;
}

export function Table({ columns, rows, empty = "No records" }) {
  if (!rows.length) return <p>{empty}</p>;
  return <ScrollTable label={columns.join(", ")}>
    <thead><tr>{columns.map((column) => <th scope="col" key={column}>{column}</th>)}</tr></thead>
    <tbody>{rows.map(([key, ...cells]) => <tr key={key}>{cells.map((cell, index) => <td key={columns[index]}>{cell}</td>)}</tr>)}</tbody>
  </ScrollTable>;
}

export function limitLabel(key) {
  return key.replaceAll("_", " ").replace(/\bmb\b/g, "MiB").replace(/\butc\b/g, "UTC");
}
