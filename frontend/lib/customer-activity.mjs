import { activityLabel as overviewLabel } from "./overview.mjs";

const targets = {
  "database-users": "database user", "database-grants": "database grant", databases: "database",
  "ssh-keys": "SSH key", sites: "website", domains: "domain", mailboxes: "mailbox",
  "email-forwarding-rules": "forwarding rule", backups: "backup", password: "password",
};

const accountActions = {
  "api_key.create": "Requested API key creation",
  "api_key.revoke": "Revoked an API key",
  "api_key.revoke_all": "Revoked all API keys",
  "api_key.rejected": "API key use denied",
  "auth.mfa.recovery_codes.generate": "Generated recovery codes",
  "me.sftp.password_auth.toggle": "Changed SFTP password access",
  "me.ssh_keys.create": "Added SSH key",
  "me.ssh_keys.delete": "Deleted SSH key",
  "me.sites.site_deploy": "Requested website publishing",
  "me.sites.site_start": "Requested website start",
  "me.sites.site_stop": "Requested website stop",
  "me.sites.site_delete": "Requested website deletion",
};

export function activityLabel(action = "", target = "") {
  const http = /^http[. _](get|post|patch|put|delete)$/i.exec(action);
  if (!http) return Object.hasOwn(accountActions, action) ? accountActions[action] : overviewLabel(action);
  if (target === "/api/auth/login") return "Sign-in request";
  if (target === "/api/auth/logout") return "Sign-out request";
  const parts = target.split("?")[0].split("/");
  const resource = [...parts].reverse().find((part) => Object.hasOwn(targets, part));
  const verb = { get: "Viewed", post: "Submitted", patch: "Updated", put: "Updated", delete: "Deleted" }[http[1].toLowerCase()];
  return `${verb} ${targets[resource] || "account request"}`;
}
