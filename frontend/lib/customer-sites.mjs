export function domainStep(domain) {
  if (!domain) return 2;
  if (domain.VerificationStatus === "verified") return domain.DNSStatus === "pointing" ? 6 : 5;
  if (domain.VerificationStatus === "failed" || domain.ProofCheckedAt) return 4;
  return 3;
}

export function recentSiteJobs(entries, siteIDs) {
  const sites = new Set(siteIDs);
  const jobs = new Map();
  for (const entry of entries) {
    const action = /^(?:me\.sites\.)(site_deploy|site_start|site_stop|site_delete|deploy|start|stop|delete)$/.exec(entry.Action || entry.action);
    const id = Number(/^site:(\d+)$/.exec(entry.Target || entry.target)?.[1]);
    if (!action || !sites.has(id) || jobs.has(id)) continue;
    try {
      const job = JSON.parse(entry.Metadata || entry.metadata || "{}").job_id;
      if (Number.isSafeInteger(job) && job > 0) jobs.set(id, job);
    } catch { /* Ignore malformed historical metadata. */ }
  }
  return jobs;
}
