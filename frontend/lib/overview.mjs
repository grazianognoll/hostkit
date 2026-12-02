export function recentJobReferences(entries, limit = 6) {
  if (limit <= 0) return [];
  const jobs = new Map();
  for (const entry of entries) {
    const action = entry.Action || entry.action || "";
    const target = entry.Target || entry.target || "";
    let jobId = Number(/^job:(\d+)$/.exec(target)?.[1]);
    if (!jobId && /^(me\.sites\.(deploy|start|stop|delete)|backups\.(backup|restore))$/.test(action)) {
      try { jobId = JSON.parse(entry.Metadata || entry.metadata || "{}").job_id; } catch { /* Legacy audit detail can be absent. */ }
    }
    if (!Number.isSafeInteger(jobId) || jobId < 1 || jobs.has(jobId)) continue;
    const href = action.startsWith("me.sites.") ? "/sites/domains"
      : action.startsWith("backups.") ? "/backups"
      : /^me\.(database|user|grant)\./.test(action) ? "/databases" : "/settings/audit";
    jobs.set(jobId, { id: jobId, href, label: activityLabel(action) });
    if (jobs.size === limit) break;
  }
  return [...jobs.values()];
}

export function activityLabel(action) {
  const labels = {
    "auth.login": "Signed in", "auth.logout": "Signed out",
    "me.sites.create": "Site created", "me.sites.deploy": "Site deployment",
    "me.sites.start": "Site start", "me.sites.stop": "Site stop", "me.sites.delete": "Site removal",
    "me.database.queue": "Database operation", "me.user.queue": "Database user operation",
    "me.grant.queue": "Database access operation", "backups.backup": "Backup", "backups.restore": "Restore",
  };
  if (!action) return "Account activity";
  return Object.hasOwn(labels, action) ? labels[action] : action[0].toUpperCase() + action.slice(1).replace(/[._-]+/g, " ");
}

export function diskLevel(usage) {
  if (!usage) return undefined;
  if (usage.over_quota) return "limit";
  if (!(usage.disk_limit_bytes > 0)) return undefined;
  const ratio = usage.disk_bytes / usage.disk_limit_bytes;
  return ratio >= 1 ? "limit" : ratio >= .85 ? "near" : undefined;
}
