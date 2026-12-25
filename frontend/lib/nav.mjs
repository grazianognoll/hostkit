const account = [
  ["Account", "/settings/profile", "user"],
];
const accountPaths = [
  "/settings/profile", "/settings/security", "/settings/password", "/settings/access",
  "/settings/notifications", "/settings/api-keys", "/settings/audit",
];
const customer = [
  ["", [["Overview", "/", "home"]]],
  ["Websites", [["Websites", "/sites/domains", "globe"]]],
  ["Databases", [["Databases", "/databases", "database"]]],
  ["Email", [["Email", "/mail/mailboxes", "mail"]]],
  ["Backups", [["Backups", "/backups", "archive"]]],
  ["Billing", [["Billing", "/billing", "card"]]],
  ["Account", account],
];
const admin = [
  ["", [["Home", "/admin/dashboard", "home"]]],
  ["Customers", [
    ["Customers", "/admin/tenants", "user"],
    ["Resellers", "/admin/resellers", "user"],
  ]],
  ["Plans & billing", [
    ["Plans", "/admin/plans", "archive"],
    ["Billing", "/admin/billing", "card"],
  ]],
  ["System", [
    ["System health", "/admin/health", "activity"],
    ["Backups", "/admin/backups", "archive"],
    ["Servers", "/admin/agents", "database"],
    ["Import from cPanel", "/admin/cpanel", "archive"],
  ]],
  ["Settings", [
    ["Platform settings", "/admin/settings", "grid"],
    ["API keys", "/admin/api-keys", "key"],
  ]],
  ["Account", account],
];

const reseller = [
  ["", [["Home", "/reseller", "home"]]],
  ["Customers", [["Customers", "/reseller/customers", "user"]]],
  ["Plans", [["Plans", "/reseller/plans", "archive"]]],
  ["Branding", [["Branding", "/reseller/branding", "grid"]]],
  ["Billing & payouts", [["Billing & payouts", "/reseller/billing", "card"]]],
  ["API keys", [["API keys", "/reseller/api-keys", "key"]]],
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
    return path === "/reseller" || path.startsWith("/reseller/") || accountPaths.includes(path);
  }
  if (path === "/" || ["/settings/profile", "/settings/security", "/settings/password"].includes(path)
    || ((role === "client" || impersonating || role === "reseller") && accountPaths.includes(path))) {
    if (path === "/settings/notifications") return role === "client" && !impersonating;
    return true;
  }
  const isAdmin = path === "/admin" || path.startsWith("/admin/");
  return impersonating || role === "client" ? !isAdmin : role === "admin" && isAdmin;
}
