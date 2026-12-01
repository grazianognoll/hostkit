export function canRequestRecreation(item) {
  if (item.resolved_at || ["queued", "attempting"].includes(item.recreate_status) ||
      item.actual !== "absent" || ["absent", "blocked"].includes(item.expected)) return false;
  const prefix = item.resource.split(":")[0];
  if (item.kind === "mail") return /^(domain|mailbox|alias):[^:]+$/.test(item.resource);
  if (item.kind === "routes") return /^site-\d+-web$/.test(prefix);
  if (item.kind === "postgres_schema") return prefix === "grant";
  return ["mysql", "postgres"].includes(item.kind) && ["db", "user", "grant"].includes(prefix);
}

export function recreationLabel(item) {
  const status = item.recreate_status || item.resolution_reason;
  const label = status ? status.replaceAll("_", " ") : "—";
  return item.credentials_reset_required ? `${label} · Password reset required` : label;
}
