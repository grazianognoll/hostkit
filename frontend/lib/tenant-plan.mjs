const usageFields = {
  max_sites: "sites",
  max_cron_jobs: "cron jobs",
  max_domains: "domains",
  max_databases: "databases",
  max_database_users: "database_users",
  max_mailboxes: "mailboxes",
  mailcow_mailboxes: "mailboxes",
  max_disk_mb: "disk_bytes",
  mailcow_quota_mb: "mail_bytes",
};

export function usageForLimit(limit, usage) {
  const field = usageFields[limit];
  if (typeof field !== "string") return null;
  const measured = usage[field];
  if (measured == null) return null;
  return field.endsWith("_bytes") ? measured / 1048576 : measured;
}

export function changedOverrides(limits, saved, form) {
  const updates = {};
  for (const key of Object.keys(limits)) {
    const raw = form.get(key);
    if (typeof raw !== "string") continue;
    const next = raw === "" ? null : Number(raw);
    if (next !== null && (!/^\d+$/.test(raw) || !Number.isSafeInteger(next))) {
      throw new Error("Enter whole numbers for plan overrides");
    }
    if (next !== (saved?.[key] ?? null)) updates[key] = next;
  }
  return updates;
}
