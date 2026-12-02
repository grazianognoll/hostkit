export const scopeGroups = [
  ["Read access", [
    ["read", "Read tenant resources", "View sites, databases, mail, backups, job status, usage, and activity. This can expose operational details."],
    ["billing:read", "Read billing", "View plan and subscription details."],
  ]],
  ["Sites and deployments", [
    ["sites:write", "Manage sites and domains", "Create and remove sites, change runtimes, and change domain routing."],
    ["deploy", "Deploy and control sites", "Publish, start, or stop sites. Stopping a site interrupts traffic."],
  ]],
  ["Data and mail", [
    ["databases:write", "Manage databases and grants", "Create and drop databases, rotate database passwords, and change access."],
    ["notifications:write", "Manage notification preferences", "Change your optional quota and certificate notices."],
    ["mail:write", "Manage mail", "Change mail domains, mailboxes, and forwarding rules."],
    ["dns:write", "Manage DNS records", "Edit verified DNS zones and publish mail records. Changes can interrupt traffic or mail delivery."],
    ["backups:write", "Run and restore backups", "Start backups and restore snapshots. Restores can replace data."],
  ]],
  ["Administration", [
    ["admin:read", "Read panel operations", "View tenant, job, health, and plan listings across the panel."],
    ["admin:write", "Admin write scope", "Reserved. This scope currently authorizes no operations."],
  ]],
];

const customerNonBilling = scopeGroups.slice(0, 3).flatMap(([, scopes]) => scopes.map(([scope]) => scope))
  .filter((scope) => scope !== "billing:read");

export const keyPresets = [
  ["Read-only", ["read"]],
  ["Site deployer", ["read", "deploy"]],
  ["Full access (no billing)", customerNonBilling],
];

export function presetScopes(preset, available) {
  return preset.filter((scope) => available.includes(scope));
}

export function isCIDR(raw) {
  const parts = raw.split("/");
  if (parts.length !== 2 || !/^(0|[1-9]\d*)$/.test(parts[1])) return false;
  const [address, length] = parts;
  const bits = Number(length);
  if (!address.includes(":")) {
    const octets = address.split(".");
    return bits <= 32 && octets.length === 4 &&
      octets.every((octet) => /^(0|[1-9]\d{0,2})$/.test(octet) && Number(octet) <= 255);
  }
  if (bits > 128 || !/^[0-9a-f:.]+$/i.test(address)) return false;
  try {
    const normalized = new URL(`http://[${address}]`).hostname;
    return !/^\[::ffff:/i.test(normalized);
  } catch {
    return false;
  }
}

export function parseCIDRs(raw) {
  const entries = raw.trim().split(/[\s,]+/).filter(Boolean);
  if (entries.length > 32) return { error: "Enter at most 32 CIDRs." };
  if (entries.some((entry) => !isCIDR(entry))) return { error: "Enter valid CIDRs, such as 203.0.113.8/32 or 2001:db8::/48." };
  return { entries };
}
