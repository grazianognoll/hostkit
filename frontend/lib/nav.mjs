const account = [
  ["Profile", "/settings/profile", "user"],
  ["Security", "/settings/security", "shield"],
  ["Password", "/settings/password", "key"],
];
const customer = [
  ["", [["Overview", "/", "home"]]],
  ["Websites", [["Sites & domains", "/sites/domains", "globe"], ["Cron jobs", "/cron", "activity"]]],
  ["Databases", [["Databases", "/databases", "database"]]],
  ["Email", [
    ["Mailboxes", "/mail/mailboxes", "mail"],
    ["Mail domains", "/mail/domains", "globe"],
    ["Forwarding", "/email/forwarding", "arrow"],
  ]],
  ["Backups", [["Backups", "/backups", "archive"]]],
  ["Billing", [["Billing", "/billing", "card"]]],
  ["Account", [
    ...account.slice(0, 2), ["Access (SFTP & SSH)", "/settings/access", "key"],
    account[2], ["Notifications", "/settings/notifications", "mail"], ["API keys", "/settings/api-keys", "key"], ["Activity", "/settings/audit", "activity"],
  ]],
];
const admin = [
  ["", [["Overview", "/admin/dashboard", "home"]]],
  ["Customers", [
    ["Tenants", "/admin/tenants", "user"], ["Resellers", "/admin/resellers", "user"], ["Plans", "/admin/plans", "archive"],
    ["Billing", "/admin/billing", "card"],
  ]],
  ["Operations", [
    ["Jobs", "/admin/jobs", "activity"], ["Notifications", "/admin/notifications", "mail"], ["Health", "/admin/health", "activity"],
    ["Backups", "/admin/backups", "archive"], ["cPanel imports", "/admin/cpanel", "archive"], ["Agents", "/admin/agents", "database"],
    ["Migrations", "/admin/migrations", "activity"],
  ]],
  ["Platform", [["Features", "/admin/features", "grid"], ["Settings", "/admin/settings", "grid"], ["Security", "/admin/security", "shield"], ["API keys", "/admin/api-keys", "key"]]],
  ["Account", account],
];

const reseller = [
  ["", [["Overview", "/reseller", "home"]]],
  ["Account", account],
];

export function navigationFor(role, impersonating = false) {
  if (impersonating) return customer.map(([group, links]) =>
    [group, links.filter(([, href]) => href !== "/settings/notifications")]);
  if (role === "client") return customer;
  if (role === "reseller") return reseller;
  return role === "admin" ? admin : [];
}

export function canOpen(path, role, impersonating = false) {
  if (!impersonating && role !== "admin" && role !== "client" && role !== "reseller") return false;
  if (role === "reseller") {
    return path === "/reseller" || path.startsWith("/reseller/") || account.some(([, href]) => path === href);
  }
  if (path === "/" || account.some(([, href]) => path === href)) return true;
  if (path === "/settings/notifications") return role === "client" && !impersonating;
  const isAdmin = path === "/admin" || path.startsWith("/admin/");
  return impersonating || role === "client" ? !isAdmin : role === "admin" && isAdmin;
}
