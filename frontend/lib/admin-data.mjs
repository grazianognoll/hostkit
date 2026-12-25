export function tenantIdentity(row) {
  return { id: row.ID ?? row.id, name: row.ClientName ?? row.client_name,
    account: row.LinuxUser ?? row.linux_user, status: row.Status ?? row.status };
}

export function filterTenants(rows, { search, status, sort }) {
  const query = search.trim().toLowerCase();
  const matches = rows.map(tenantIdentity).filter((row) =>
    (!status || row.status === status) && [row.name, row.account, row.id].some((value) => String(value ?? "").toLowerCase().includes(query)));
  return matches.sort((a, b) => sort === "newest" ? b.id - a.id :
    (sort === "descending" ? -1 : 1) * a.name.localeCompare(b.name) || a.id - b.id);
}

export function jobIdentity(row) {
  return { id: row.ID ?? row.id, type: row.Type ?? row.type, tenant: row.TenantID ?? row.tenant_id,
    status: row.Status ?? row.status, attempts: row.Attempts ?? row.attempts,
    maxAttempts: row.MaxAttempts ?? row.max_attempts, result: row.Error ?? row.error ?? row.output };
}

export function tenantRemoved(status) {
  return ["deleting", "deletion_failed", "deleted"].includes(status);
}

export function removedTenantIds(tenants = []) {
  return new Set(tenants.filter((row) => tenantRemoved(row.Status ?? row.status)).map((row) => row.ID ?? row.id));
}

export function jobBelongsToRemovedTenant(job, removed) {
  const tenant = job.tenant ?? job.TenantID ?? job.tenant_id;
  return tenant != null && removed.has(Number(tenant));
}

export function attentionJobs(jobs = [], tenants = [], { includeRemoved = false } = {}) {
  const removed = removedTenantIds(tenants);
  return jobs.map(jobIdentity).filter((job) => ["dead", "failed"].includes(job.status) &&
    (includeRemoved || !jobBelongsToRemovedTenant(job, removed)));
}

export function filterJobs(rows, { status, type, tenant, includeRemoved = true, tenants = [] }) {
  const removed = includeRemoved ? new Set() : removedTenantIds(tenants);
  return rows.filter((row) => (!status || row.status === status) &&
    (!type || row.type === type) && (!tenant || String(row.tenant) === tenant) &&
    (includeRemoved || !jobBelongsToRemovedTenant(row, removed)));
}

export function words(value) {
  const text = String(value ?? "").replaceAll("_", " ");
  return text ? text[0].toUpperCase() + text.slice(1) : "—";
}

export function humanizeJobResult(result) {
  if (!result) return { summary: "—" };
  if (result === "[redacted]") return { summary: "Result withheld" };
  try {
    const value = typeof result === "string" ? JSON.parse(result) : result;
    const raw = JSON.stringify(value, null, 2);
    if (typeof value?.result === "string") {
      if (!/^\s*[\[{]/.test(value.result)) return { summary: value.result ? value.result[0].toUpperCase() + value.result.slice(1) : "—", raw };
      const nested = humanizeJobResult(value.result);
      return { summary: nested.summary, items: nested.items, raw };
    }
    if (Array.isArray(value?.targets)) return { summary: `Backup targets recorded: ${value.targets.length}`, raw };
    if (value && !Array.isArray(value) && typeof value === "object") {
      const items = Object.entries(value).filter(([, entry]) => ["string", "boolean", "number"].includes(typeof entry) && !/^\s*[\[{]/.test(String(entry)))
        .map(([key, entry]) => [words(key), typeof entry === "boolean" ? (entry ? "Yes" : "No") : String(entry)]);
      if (items.length) return { items, raw };
    }
    return { summary: "Structured result available", raw };
  } catch {
    return { summary: /^agent error \(\d+\)$/.test(result) ? "The hosting agent rejected this request. Review the resource and agent health before retrying." : result,
      detail: /^agent error \(\d+\)$/.test(result) ? result : undefined };
  }
}

export function parseJobInput(value) {
  try {
    const input = JSON.parse(value);
    if (input && typeof input === "object" && !Array.isArray(input)) return { input };
  } catch { return { error: "Enter valid JSON, such as {}." }; }
  return { error: "Enter a JSON object." };
}

export function validateTenant(name, password) {
  return { name: name.trim() ? "" : "Enter a tenant name.",
    password: /[A-Z]/.test(password) && /[a-z]/.test(password) && /\d/.test(password) && [...password.trim()].length >= 12 ? "" : "Use at least 12 characters with upper, lower, and a number." };
}

export function wholeNumber(value, { min = 0, max = Number.MAX_SAFE_INTEGER } = {}) {
  return /^\d+$/.test(value) && Number(value) >= min && Number(value) <= max;
}

export function healthState(value) {
  if (value === true || value === "ok" || value === "ready") return "ok";
  if (value === false || ["down", "unreachable", "error", "failed"].includes(value)) return "down";
  if (value === "disabled") return "disabled";
  return "degraded";
}

export const manualActions = {
  collect_resource_usage: "Collect resource usage",
  collect_access_stats: "Collect access statistics",
  site_status: "Check site status",
  set_disk_quota: "Set disk quota",
};

export function jobControls(row) {
  if ((row.Type ?? row.type) !== "agent_action") return [];
  try {
    const payload = JSON.parse(row.Payload ?? row.payload);
    if (!payload || !Object.hasOwn(manualActions, payload.action) || payload.managed_database) return [];
    const status = row.Status ?? row.status;
    if (status === "pending") return ["cancel"];
    if (status === "dead" && !payload.encrypted_fields) return ["retry"];
  } catch { return []; }
  return [];
}

export function validateAgent({ name, url, token }) {
  let validURL = false;
  try {
    const address = new URL(url);
    validURL = ["http:", "https:"].includes(address.protocol) && !address.username && !address.password && !address.search && !address.hash;
  } catch { /* Leave the URL invalid. */ }
  return {
    name: name.trim() ? "" : "Enter an agent name.",
    url: validURL ? "" : "Enter an HTTP or HTTPS URL without credentials, query parameters or a fragment.",
    token: token.trim() ? "" : "Enter the agent token.",
  };
}

export function provisionedUser(entries, tenant) {
  const creation = entries.find((entry) => entry.Action === "admin.tenant.create" &&
    entry.Result === "success" && entry.Target === `tenant:${tenant}` && String(entry.TenantID) === String(tenant));
  try {
    const id = JSON.parse(creation?.Metadata).user_id;
    return Number.isSafeInteger(id) && id > 0 ? id : null;
  } catch { return null; }
}

export function filterInventory(rows, { status, sort, dateField }) {
  return rows.filter((row) => !status || row.status === status).sort((a, b) =>
    (sort === "name" ? 0 : (Date.parse(b[dateField]) || 0) - (Date.parse(a[dateField]) || 0)) || a.name.localeCompare(b.name));
}

export function paginate(rows, requested, size) {
  const pages = Math.max(1, Math.ceil(rows.length / size));
  const page = Math.max(1, Math.min(pages, requested));
  const start = (page - 1) * size;
  return { page, pages, rows: rows.slice(start, start + size) };
}

export function agentHealth(agent, now = Date.now()) {
  if (agent.state === "quarantined" || agent.status !== "active") return "disabled";
  if (!agent.last_seen_at || !Number.isFinite(Date.parse(agent.last_seen_at))) return "unknown";
  return now - Date.parse(agent.last_seen_at) < 120000 ? "ok" : "degraded";
}
