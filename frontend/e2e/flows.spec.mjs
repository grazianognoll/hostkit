import { readFile } from "node:fs/promises";
import { expect } from "@playwright/test";
import { credentials, test } from "./mock-api.mjs";

async function signIn(page, { username, password }) {
  await page.waitForLoadState("networkidle");
  await page.getByLabel("Username").fill(username);
  await page.getByLabel(/^Password\b/).fill(password);
  await page.getByRole("button", { name: "Sign in", exact: true }).click();
}

test("customer sign-in preserves a safe next path and query", async ({ page, apiMock }) => {
  await apiMock(null);
  const next = "/mail/domains/dns?domain_id=1";
  await page.goto("/login?next=" + encodeURIComponent(next));
  await signIn(page, credentials.client);
  await expect(page).toHaveURL(next);
  await expect(page.getByRole("heading", { name: "Mail DNS", exact: true })).toBeVisible();
  await expect(page.getByRole("button", { name: "Copy current value" })).toBeVisible();
});

test("customer sign-in rejects an off-site next URL", async ({ page, apiMock }) => {
  await apiMock(null);
  await page.goto("/login?next=" + encodeURIComponent("https://outside.example.test/path"));
  await signIn(page, credentials.client);
  await expect(page).toHaveURL("/");
  await expect(page.getByRole("heading", { name: "Overview", exact: true })).toBeVisible();
});

test("admin sign-in prompts for an authenticator code before opening the dashboard", async ({ page, apiMock }) => {
  const api = await apiMock(null);
  await page.goto("/login");
  const code = page.getByLabel(/^Authenticator code\b/);
  await expect(code).toHaveCount(0);
  await signIn(page, credentials.admin);
  await expect(code).toBeFocused();
  await expect(page).toHaveURL("/login");
  await code.fill(credentials.admin.totp_code);
  await code.press("Enter");
  await expect(page).toHaveURL("/admin/dashboard");
  await expect(page.getByRole("heading", { name: "Admin dashboard", exact: true })).toBeVisible();
  expect(api.calls.filter(({ path }) => path === "/api/auth/login").map(({ hasTotp }) => hasTotp))
    .toEqual([false, true]);
});

test("a customer cannot load an admin page", async ({ page, apiMock }) => {
  await apiMock("client");
  await page.goto("/admin/tenants/1");
  await expect(page.getByRole("heading", { name: "You don’t have access" })).toBeVisible();
  await expect(page.getByRole("link", { name: "Go to overview" })).toHaveAttribute("href", "/");
});

test("an admin explicitly opts into cPanel service restore", async ({ page, apiMock }) => {
  await apiMock("admin");
  await page.goto("/admin/cpanel");
  await page.getByRole("row", { name: /import-ABCDEFGHIJKLMNOPQRSTUVWXYZ/ }).getByRole("button", { name: "Review plan" }).click();
  await page.getByRole("button", { name: "Import draft websites" }).click();
  const dialog = page.getByRole("dialog");
  const restore = dialog.getByRole("checkbox", { name: "Restore archived MySQL databases and users" });
  const mail = dialog.getByRole("checkbox", { name: "Restore archived mailboxes, messages and forwarders" });
  await expect(restore).not.toBeChecked();
  await expect(mail).not.toBeChecked();
  const tls = dialog.getByRole("checkbox", { name: /Use a compatible archived TLS certificate/ });
  await expect(tls).not.toBeChecked();
  await restore.focus();
  await restore.press("Space");
  await expect(restore).toBeChecked();
  await mail.check();
  await tls.check();
  const cron = dialog.getByRole("checkbox", { name: "Import compatible crontab entries as disabled jobs" });
  await expect(cron).not.toBeChecked();
  await cron.check();
  const confirmation = page.waitForRequest((request) => request.method() === "POST" && request.url().endsWith("/confirm"));
  await dialog.getByRole("button", { name: "Confirm", exact: true }).click();
  expect((await confirmation).postDataJSON()).toEqual({ confirm_restore_mysql: true, confirm_restore_mail: true, confirm_restore_tls: true, confirm_restore_cron: true, plan_id: 0 });
  await expect(dialog).toHaveCount(0);
});

test("an admin can queue selected WHM accounts and see progress", async ({ page, apiMock }) => {
  await apiMock("admin");
  await page.goto("/admin/cpanel");
  await page.getByText("Advanced", { exact: true }).click();
  await page.getByLabel("Saved source").selectOption("migration");
  await expect(page.getByText("polling", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "Test and list accounts" }).click();
  await page.getByRole("checkbox", { name: "Select example", exact: true }).check();
  const queued = page.waitForRequest((request) => request.method() === "POST" && request.url().endsWith("/migration/pulls"));
  await page.getByRole("button", { name: "Queue selected accounts" }).click();
  expect((await queued).postDataJSON()).toEqual({ accounts: ["example"], files_later: false });
});

test("DNS cutover stays read-only until the admin confirms the diff", async ({ page, apiMock }) => {
  const api = await apiMock("admin");
  await page.goto("/admin/cpanel");
  await page.getByRole("row", { name: /import-BCDEFGHIJKLMNOPQRSTUVWXYZ2/ }).getByRole("button", { name: "Review plan" }).click();
  await page.getByLabel("Archived zone").selectOption("example.org");
  await expect(page.getByText("203.0.113.1", { exact: true })).toBeVisible();
  expect(api.calls.filter(({ method, path }) => method === "POST" && path.endsWith("/dns/example.org"))).toHaveLength(0);
  await page.getByRole("button", { name: "Publish DNS…" }).click();
  const request = page.waitForRequest((request) => request.method() === "POST" && request.url().endsWith("/dns/example.org"));
  await page.getByRole("dialog").getByRole("button", { name: "Confirm publish" }).click();
  expect((await request).postDataJSON()).toEqual({ confirm_publish_dns: true, revision: "reviewed-diff" });
});

test("a missing session redirects to sign-in with the original destination", async ({ page, apiMock }) => {
  await apiMock(null);
  const next = "/mail/domains/dns?domain_id=1";
  await page.goto(next);
  await expect(page).toHaveURL("/login?next=" + encodeURIComponent(next));
  await expect(page.getByRole("heading", { name: "Sign in" })).toBeVisible();
});

test("color theme persists after reload", async ({ page, apiMock }) => {
  await apiMock("client");
  await page.goto("/");
  await expect(page.getByRole("heading", { name: "Overview", exact: true })).toBeVisible();
  await page.getByRole("button", { name: /fixture-client/ }).click();
  const picker = page.getByLabel("Color theme");
  const html = page.locator("html");
  for (const theme of ["dark", "light"]) {
    await picker.selectOption(theme);
    await expect(html).toHaveAttribute("data-theme", theme);
    await page.reload();
    await expect(html).toHaveAttribute("data-theme", theme);
    await page.getByRole("button", { name: /fixture-client/ }).click();
    await expect(page.getByLabel("Color theme")).toHaveValue(theme);
  }
});

test("mobile drawer traps focus in both directions and returns it on Escape", async ({ page, apiMock, isMobile }) => {
  test.skip(!isMobile, "The drawer is available at mobile widths.");
  await apiMock("client");
  await page.goto("/");
  const trigger = page.getByRole("button", { name: "Open navigation" });
  await trigger.focus();
  await page.keyboard.press("Enter");
  const dialog = page.getByRole("dialog", { name: "Navigation" });
  const close = dialog.getByRole("button", { name: "Close dialog" });
  const last = dialog.getByRole("link").last();
  await expect(close).toBeFocused();
  await page.keyboard.press("Shift+Tab");
  await expect(last).toBeFocused();
  await page.keyboard.press("Tab");
  await expect(close).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(dialog).toBeHidden();
  await expect(trigger).toBeFocused();
});

const deletions = [
  { url: "/sites/domains", name: "fixture-site", trigger: "Delete site", confirm: "Delete site",
    path: "/api/me/sites/1", query: "", success: "Site deleted" },
  { url: "/databases", name: "t0000000000000001_store", trigger: "Drop", confirm: "Drop database",
    path: "/api/me/databases", query: "?database_id=1", success: "Database dropped" },
];

for (const { url, name, trigger, confirm, path, query, success } of deletions) {
  test(`${confirm} requires the exact name and announces success`, async ({ page, apiMock }) => {
    const api = await apiMock("client");
    await page.goto(url);
    let opener;
    if (url === "/sites/domains") {
      await page.goto("/sites/domains?site=1");
      await page.getByRole("tab", { name: "Advanced" }).click();
      await page.getByRole("tab", { name: "Website type" }).click();
      opener = page.getByRole("button", { name: trigger, exact: true });
    } else {
      opener = page.getByRole("row").filter({ hasText: name }).getByRole("button", { name: trigger, exact: true });
    }
    const dialog = page.getByRole("dialog", { name: confirm + "?" });
    const input = dialog.getByLabel("Confirm the name");
    const submit = dialog.getByRole("button", { name: confirm, exact: true });
    await opener.focus();
    await page.keyboard.press("Enter");
    await expect(submit).toBeDisabled();
    await input.fill(name.toUpperCase());
    await expect(submit).toBeDisabled();
    await input.fill(name + " ");
    await expect(submit).toBeDisabled();
    await input.fill(name);
    await expect(submit).toBeEnabled();
    await page.keyboard.press("Escape");
    await expect(dialog).toBeHidden();
    await expect(opener).toBeFocused();
    const deletes = () => api.calls.filter(({ method }) => method === "DELETE");
    expect(deletes()).toEqual([]);

    await page.keyboard.press("Enter");
    await expect(submit).toBeDisabled();
    await input.fill(name);
    await input.press("Enter");
    await expect(dialog).toBeHidden();
    await expect(page.locator('[aria-live="polite"]').filter({ hasText: success })).toBeVisible();
    expect(deletes()).toEqual([expect.objectContaining({ path, query })]);
  });
}

async function tabTo(page, target) {
  for (let step = 0; step < 30; step++) {
    await page.keyboard.press("Tab");
    if (await target.evaluate((element) => element === document.activeElement)) return;
  }
  await expect(target).toBeFocused();
}

test("keyboard alone can submit sign-in and reach the primary navigation", async ({ page, apiMock, isMobile }) => {
  await apiMock(null);
  await page.goto("/login");
  await page.waitForLoadState("networkidle");
  await tabTo(page, page.getByLabel("Username"));
  await page.keyboard.type(credentials.client.username);
  await tabTo(page, page.getByLabel(/^Password\b/));
  await page.keyboard.type(credentials.client.password);
  await tabTo(page, page.getByRole("button", { name: "Sign in", exact: true }));
  await page.keyboard.press("Enter");
  await expect(page.getByRole("heading", { name: "Overview", exact: true })).toBeVisible();
  if (isMobile) {
    await tabTo(page, page.getByRole("button", { name: "Open navigation" }));
    await page.keyboard.press("Enter");
  }
  const nav = page.getByRole("navigation", { name: "Primary" });
  await tabTo(page, nav.getByRole("link", { name: "Overview" }));
  await expect(nav.getByRole("link", { name: "Overview" })).toHaveAttribute("aria-current", "page");
});

test("customer creates an API key, saves it once, and revokes it", async ({ page, apiMock }) => {
  await apiMock("client");
  await page.goto("/settings/api-keys");
  await page.getByRole("button", { name: "Create API key", exact: true }).click();
  let dialog = page.getByRole("dialog", { name: "Create API key" });
  await dialog.getByLabel(/^Name/).fill("Deployment integration");
  await dialog.getByRole("button", { name: "Site deployer" }).click();
  await dialog.getByLabel(/^Current password/).fill(credentials.client.password);
  await dialog.getByRole("button", { name: "Create key", exact: true }).click();
  dialog = page.getByRole("dialog", { name: "Save your API key" });
  await expect(dialog.getByRole("textbox", { name: "API key", exact: true })).toHaveValue(/^hk_live_/);
  await expect(dialog.getByRole("button", { name: "Done" })).toBeDisabled();
  await page.keyboard.press("Escape");
  await expect(dialog).toBeVisible();
  await dialog.getByLabel("I have stored this key").check();
  await dialog.getByRole("button", { name: "Done" }).click();
  await expect(dialog).toHaveCount(0);
  const row = page.getByRole("row").filter({ hasText: "Deployment integration" });
  await expect(row.getByText("hk_live_mnopqrstuq…")).toBeVisible();
  await row.getByRole("button", { name: "Revoke Deployment integration" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Revoke key", exact: true }).click();
  await expect(row.getByText("Revoked", { exact: true })).toBeVisible();
});

test("manage site environment and read logs", async ({ page, apiMock }) => {
  const mock = await apiMock("client");
  await page.goto("/sites/domains?site=1");
  await page.getByRole("tab", { name: "Advanced" }).click();
  await page.getByRole("tab", { name: "Environment" }).click();
  await expect(page.getByText("54321abcde12")).toBeVisible();
  await page.getByRole("button", { name: "Add variable" }).click();
  await page.getByLabel("Variable name").fill("NEW_TOKEN");
  await page.getByLabel("Value", { exact: true }).fill("write-only-value");
  await page.getByRole("button", { name: "Save variable" }).click();
  await expect(page.getByRole("row").filter({ hasText: "NEW_TOKEN" })).toBeVisible();
  await expect(page.getByText("write-only-value")).toHaveCount(0);
  await page.getByRole("button", { name: "Edit NEW_TOKEN" }).click();
  await expect(page.getByLabel("Value", { exact: true })).toHaveValue("");
  await page.getByLabel("Value", { exact: true }).fill("replacement");
  await page.getByRole("button", { name: "Save variable" }).click();
  await page.getByRole("button", { name: "Delete NEW_TOKEN" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Delete variable" }).click();
  await expect(page.getByRole("row").filter({ hasText: "NEW_TOKEN" })).toHaveCount(0);
  await page.getByRole("tab", { name: "Logs", exact: true }).click();
  const logs = page.getByRole("region", { name: "Site logs" });
  await expect(logs).toContainText("Application ready");
  await page.getByRole("switch", { name: "Wrap lines" }).click();
  await expect(logs).toHaveCSS("white-space", "pre");
  await expect(page.getByRole("button", { name: "Copy logs" })).toBeEnabled();
  await page.getByLabel("Stream").selectOption("error");
  await expect(logs).toContainText("Application ready");
  const seen = page.waitForRequest((request) => request.url().includes("/logs?tail=200&stream=error"));
  await page.getByRole("button", { name: "Refresh logs" }).click();
  await seen;
  expect(mock.calls.some(({method, path}) => method === "PATCH" && path.endsWith("/env/NEW_TOKEN"))).toBe(true);
});

test("configure PHP and download filtered logs", async ({ page, apiMock }) => {
  const mock = await apiMock("client");
  await page.goto("/sites/domains?site=1");
  await page.getByRole("tab", { name: "Advanced" }).click();
  await page.getByRole("tab", { name: "PHP", exact: true }).click();
  await page.getByLabel("PHP version").selectOption("8.3");
  await page.getByLabel("PHP memory limit (MiB)").fill("40");
  await page.getByRole("checkbox", { name: "intl", exact: true }).check();
  await page.getByRole("button", { name: "Save PHP settings" }).click();
  await expect.poll(() => mock.calls.find(({ method, path }) => method === "PATCH" && path.endsWith("/php"))?.body).toEqual({
    runtime_version: "8.3", settings: { memory_limit: "40", extensions: "intl" },
  });
  await page.getByRole("tab", { name: "Logs", exact: true }).click();
  await page.getByLabel("Stream").selectOption("php");
  await page.getByLabel("Since (local time)").fill("2026-01-02T12:00");
  await page.getByLabel("Until (local time)").fill("2026-01-02T13:00");
  await page.getByLabel("Server filter").fill("Application");
  const filtered = page.waitForRequest((request) => {
    const query = new URL(request.url()).searchParams;
    return query.get("stream") === "php" && query.get("grep") === "Application" &&
      query.has("since") && query.has("until");
  });
  await page.getByRole("button", { name: "Apply filters" }).click();
  await filtered;
  const log = page.getByRole("region", { name: "Site logs" });
  await expect(log).toHaveText("Application ready");
  const local = page.getByLabel("Search displayed logs");
  await local.fill("missing");
  await expect(log).toHaveCount(0);
  await local.clear();
  const downloaded = page.waitForEvent("download");
  await page.getByRole("button", { name: "Download logs" }).click();
  const file = await downloaded;
  expect(file.suggestedFilename()).toBe("site-php.log");
  expect(await readFile(await file.path(), "utf8")).toBe("Application ready");
});

test("customer can copy an agent configuration with the current panel URL", async ({ page, context, apiMock }) => {
  await apiMock("client");
  await context.grantPermissions(["clipboard-read", "clipboard-write"]);
  await page.goto("/settings/api-keys");
  await expect(page.getByRole("heading", { name: "Connect an agent" })).toBeVisible();
  const endpoint = new URL("/mcp", page.url()).href;
  const config = page.getByRole("textbox", { name: "Cursor", exact: true });
  await expect(config).toHaveValue(/YOUR_HOSTKIT_API_KEY/);
  await page.getByRole("button", { name: "Copy Cursor config" }).click();
  await expect(page.getByRole("status").filter({ hasText: "Copied" })).toBeVisible();
  const copied = await page.evaluate(() => navigator.clipboard.readText());
  expect(JSON.parse(copied)).toEqual({
    mcpServers: { hostkit: { url: endpoint, headers: { Authorization: "Bearer YOUR_HOSTKIT_API_KEY" } } },
  });
  await expect(page.getByRole("textbox", { name: "Codex", exact: true })).toHaveValue(
    `[mcp_servers.hostkit]\nurl = "${endpoint}"\nbearer_token_env_var = "HOSTKIT_API_KEY"`,
  );
});
