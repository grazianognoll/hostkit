import { readFileSync } from "node:fs";
import { expect, test as base } from "@playwright/test";

function fixture(name) {
  return JSON.parse(readFileSync(new URL(`./fixtures/${name}.json`, import.meta.url), "utf8"));
}

const accounts = fixture("accounts");
const customer = fixture("customer");
const admin = fixture("admin");
const reseller = fixture("reseller");
const mutations = fixture("mutations");
const keyFixture = fixture("api-keys");
const csrf = "fixture-csrf";
const completedJob = { id: 8, status: "succeeded" };
const password = "fixture-password";
export const credentials = {
  client: { username: accounts.client.profile.username, password },
  admin: { username: accounts.admin.profile.username, password, totp_code: "123456" },
  reseller: { username: accounts.reseller.profile.username, password, totp_code: "123456" },
};

export async function mockApi(page, role, { stripeBilling = true, webmail = true, host = "127.0.0.1" } = {}) {
  const unmocked = [];
  const calls = [];
  const violations = [];
  const data = structuredClone({ ...customer, ...admin, ...reseller });
  if (!webmail) {
    for (const domain of data["GET /api/me/mailcow/domains"].domains) delete domain.webmail_url;
    delete data["GET /api/admin/dashboard"].health.mail.webmail_url;
  }
  const deletions = [];
  if (!stripeBilling) {
    Object.assign(data["GET /api/me/billing"], { stripe_enabled: false, portal_available: false, checkout_available: false });
    data["GET /api/admin/billing/subscriptions"].stripe_enabled = false;
  }
  data["GET /api/admin/billing/invoices"] = data["GET /api/me/billing/invoices"];
  data["GET /api/admin/tenants/1/billing/invoices"] = data["GET /api/me/billing/invoices"];
  data["GET /api/admin/tenants/2/billing/invoices"] = { items: [], next_offset: null };
  let tenantDeletion;
  let wordpress;
  let wordpressPolls = 0;
  let wordpressUpdatePolls = 0;
  let wordpressPasswordClaimed = false;
  let staging;
  let stagingPolls = 0;
  let stagingPasswordClaimed = false;
  const files = new Map([["index.html", "aGVsbG8K"]]);
  const keys = structuredClone(keyFixture.items);
  const origin = `http://${host}:${Number(process.env.HOSTKIT_E2E_PORT ?? 3111)}`;
  const cookie = { name: "hostkit_csrf", value: csrf, url: origin };
  if (role) await page.context().addCookies([cookie]);

  function removeDeletedResources() {
    for (const { key, field, id } of deletions.splice(0)) {
      data[key][field] = data[key][field].filter((row) => row.ID !== id);
    }
  }

  await page.route("**/api/**", async (route) => {
    const request = route.request();
    const url = new URL(request.url());
    const method = request.method();
    const key = `${method} ${url.pathname}`;
    const template = key.replace(/\/\d+(?=\/|$)/g, "/:id");
    const headers = {
      "Access-Control-Allow-Origin": origin,
      "Access-Control-Allow-Credentials": "true",
      "Access-Control-Allow-Methods": "GET, POST, PATCH, PUT, DELETE, OPTIONS",
      "Access-Control-Allow-Headers": "Content-Type, X-CSRF-Token, Idempotency-Key",
    };
    const send = (status, json) => route.fulfill({ status, headers, ...(json === undefined ? {} : { json }) });
    if (method === "OPTIONS" && request.headers()["access-control-request-method"]) return send(204);

    const call = { method, path: url.pathname, query: url.search };
    calls.push(call);
    if (key === "GET /api/setup/status") return send(200, { required: false, completed: true, signup_enabled: false });
    if (key === "GET /api/public/branding") return send(200, { brand_name: "HostKit", logo_url: "", primary_color: "#4434A9", support_email: "", support_url: "", custom_domain: "", reseller_id: "" });
    if (key === "GET /api/signup/status") return send(200, { enabled: true, setup_required: false, plans: [{ ID: 1, Name: "Default" }], allow_free: true });
    if (key === "GET /api/admin/settings") return send(200, { signup_enabled: false, hostkit_signup_enabled: "0", hostkit_signup_allow_free: "1", plans: [] });
    if (key === "PATCH /api/admin/settings") return send(200, { signup_enabled: false, hostkit_signup_enabled: "0" });
    if (key === "POST /api/auth/login") {
      const { username, password: supplied, totp_code } = request.postDataJSON();
      call.hasTotp = Boolean(totp_code);
      const account = Object.entries(credentials).find(([, value]) => value.username === username);
      if (!account || supplied !== password) return send(401, { error: "Invalid credentials" });
      const [nextRole, details] = account;
      if ((nextRole === "admin" || nextRole === "reseller") && totp_code !== details.totp_code) {
        return send(401, { mfa_required: true, methods: ["totp", "recovery_code"] });
      }
      role = nextRole;
      return send(200, { user: accounts[role].identity, csrf_token: csrf });
    }

    const publicMutation = ["POST /api/auth/forgot-password", "POST /api/auth/reset-password", "POST /api/setup/unlock", "POST /api/signup"].includes(key);
    const publicRead = ["GET /api/auth/oidc/status", "GET /api/setup/status", "GET /api/signup/status"].includes(key);
    const loginFinish = key === "POST /api/auth/login/passkey/finish";
    const identityRequest = key === "GET /api/me" || key === "GET /api/me/profile";
    const dynamicRead = [
      "GET /api/admin/jobs/7", "GET /api/admin/jobs/8", "GET /api/me/jobs/8",
      "GET /api/admin/tenants/1/billing/outbox",
    ].includes(key);
    const keyRequest = /^\/api\/(?:me|admin)\/api-keys(?:\/\d+|\/revoke-all)?$/.test(url.pathname);
    const wordpressRequest = /^\/api\/me\/sites\/1\/wordpress(?:-password|-versions|\/update|\/staging(?:\/(?:push|delete|password|resume))?)?$/.test(url.pathname);
    const phpMutation = key === "PATCH /api/me/sites/1/php";
    const envMutation = method !== "GET" && /^\/api\/me\/sites\/1\/env(?:\/[A-Z0-9_]+)?$/.test(url.pathname);
    const tenantDeletionRequest = url.pathname === "/api/admin/tenants/1/deletion";
    const fileOperation = key === "POST /api/me/sites/1/files";
    const webmailLaunch = key === "POST /api/me/mailcow/webmail";
    const cronItem = url.pathname.match(/^\/api\/me\/cron\/(\d+)(\/run)?$/);
    const mutation = mutations[key] ?? mutations[template];
    if (!(Object.hasOwn(data, key) || identityRequest || dynamicRead || cronItem || mutation || fileOperation || envMutation || phpMutation || wordpressRequest || loginFinish || keyRequest || tenantDeletionRequest || publicRead || webmailLaunch)) {
      unmocked.push(`${key}${url.search}`);
      return send(404, { error: "Unmocked API call" });
    }
    if (key === "GET /api/auth/oidc/status") return send(200, { enabled: false, start_url: "/api/auth/oidc/start", provider: "oidc" });

    if (loginFinish) {
      role = "admin";
      return send(200, { user: accounts.admin.identity, csrf_token: csrf });
    }
    if (!role && !publicMutation && !publicRead) return send(401, { error: "Unauthorized" });
    if (url.pathname.startsWith("/api/admin/") && role !== "admin" && key !== "POST /api/admin/impersonation/stop") {
      violations.push(`Unexpected admin API call as ${role}: ${key}`);
      return send(403, { error: "Forbidden" });
    }
    if (url.pathname.startsWith("/api/reseller/") && role !== "reseller") {
      violations.push(`Unexpected reseller API call as ${role}: ${key}`);
      return send(403, { error: "Forbidden" });
    }
    if (method !== "GET" && !publicMutation && request.headers()["x-csrf-token"] !== csrf) {
      violations.push(`Missing or incorrect CSRF header: ${key}`);
      return send(403, { error: "Invalid CSRF token" });
    }

    if (tenantDeletionRequest) {
      const tenant = data["GET /api/admin/tenants/1"];
      const name = tenant.ClientName;
      if (method === "GET") {
        return send(200, { name, status: tenant.Status, ...(tenantDeletion ? { deletion: tenantDeletion } :
          { inventory: { sites: ["Main website"], "local backup snapshots": ["snapshot-1"], "cron jobs": ["7"], "pending notifications": ["quota"], "cached Stripe invoices": data["GET /api/admin/tenants/1/billing/invoices"].items.map(({ id }) => id) } }) });
      }
      const input = request.postDataJSON();
      if (input.confirm !== true || input.name !== name) return send(400, { error: "Confirmation required" });
      tenant.Status = tenantDeletion ? "deleted" : "deletion_failed";
      tenantDeletion = { job_id: 9, backups: input.backups, completed: ["suspend services"],
        ...(tenant.Status === "deletion_failed" ? { failed_step: "mail" } : {}) };
      return send(202, { name, status: "deleting", deletion: tenantDeletion });
    }
    if (method === "POST" && /^\/api\/admin\/(?:billing\/(?:coupons|promotion-codes)|tenants\/\d+\/billing\/apply-coupon)/.test(url.pathname)) {
      call.body = request.postDataJSON();
      if (!request.headers()["idempotency-key"]) violations.push(`Missing Stripe mutation idempotency key: ${key}`);
    }
    if (webmailLaunch) {
      const input = request.postDataJSON();
      call.body = input;
      if (input?.mailbox_id !== 1) return send(404, { error: "mailbox not found" });
      return send(200, {
        sso: false, method: "GET", action: "https://webmail.example.test/?_user=hello%40fixture.example.test",
        mailbox: "hello@fixture.example.test",
        hint: "Roundcube SSO is not configured. Sign in with this mailbox address and its password.",
      });
    }
    if (fileOperation) {
      const input = request.postDataJSON();
      call.body = input;
      const { operation, path, data: encoded } = input;
      if (operation === "list") {
        const entries = [...files].filter(([name]) => path === "." && !name.includes("/"))
          .map(([name, value]) => ({ name, directory: value === null, size: value ? Buffer.from(value, "base64").length : 0 }));
        return send(200, { entries, truncated: false });
      }
      if (operation === "read" && files.has(path)) return send(200, { data: files.get(path) });
      if (operation === "edit" || operation === "upload") files.set(path, encoded);
      else if (operation === "mkdir") files.set(path, null);
      else if (operation === "delete" && input.confirm) files.delete(path);
      else return send(409, { error: "Operation refused" });
      return send(200, {});
    }
    if (key === "PATCH /api/me/notifications/preferences") {
      const prefs = data["GET /api/me/notifications/preferences"];
      Object.assign(prefs, request.postDataJSON());
      return send(200, prefs);
    }
    if (key === "POST /api/admin/notifications") {
      data["GET /api/admin/notifications"].deliveries.unshift({
        id: "notification-test", recipient: request.postDataJSON().recipient,
        created_at: 1767355200, template: "test", status: "pending", attempts: 0, error: "",
      });
      return send(...mutation);
    }
    if (key === "GET /api/me/cron" || key === "POST /api/me/cron" || cronItem) {
      const jobs = data["GET /api/me/cron"].items;
      const safe = (job) => ({ ...job, command: "", last_output: "" });
      if (key === "GET /api/me/cron") return send(200, { items: jobs.map(safe) });
      if (key === "POST /api/me/cron") {
        const item = { ...request.postDataJSON(), id: Math.max(7, ...jobs.map(({ id }) => id)) + 1 };
        jobs.push(item);
        return send(mutation[0], safe(item));
      }
      const index = jobs.findIndex(({ id }) => id === Number(cronItem[1]));
      if (index < 0) return send(404, { error: "Cron job not found" });
      const job = jobs[index];
      if (method === "GET") return send(200, job);
      if (method === "DELETE") {
        jobs.splice(index, 1);
        return send(mutation[0]);
      }
      if (method === "PATCH") Object.assign(job, request.postDataJSON());
      if (method === "POST") Object.assign(job, { last_status: "succeeded", last_exit_code: 0, last_output: "Command complete", last_run_at: 1767355200 });
      return send(mutation[0], safe(job));
    }
    if (wordpressRequest) {
      if (url.pathname.includes("/wordpress/staging")) {
        if (method === "GET") {
          if (staging?.job_status === "running" && ++stagingPolls > 1) {
            staging = staging.operation === "delete" ? undefined : {
              ...staging, phase: staging.operation === "create" ? 7 : 4, ready: true, job_status: "succeeded",
            };
          }
          return send(200, staging ?? { ready: false });
        }
        const input = request.postDataJSON();
        call.body = input;
        if (!input.confirm) return send(400, { error: "Confirmation required" });
        if (url.pathname.endsWith("/password")) {
          if (stagingPasswordClaimed) return send(404, { error: "Staging clone or password is unavailable" });
          stagingPasswordClaimed = true;
          return send(200, { username: "staging", password: "fixture-staging-password" });
        }
        const suffix = url.pathname.split("/").at(-1);
        const operation = suffix === "staging" ? "create" : suffix;
        const job_id = operation === "create" ? 21 : operation === "push" ? 22 : 23;
        stagingPolls = 0;
        staging = { ...staging, job_id, operation, phase: 1, job_status: "running",
          live_site_id: 1, staging_site_id: 3 };
        if (operation === "create") {
          Object.assign(staging, { hostname: input.hostname, basic_auth: input.basic_auth, ready: false });
        }
        return send(202, { job_id, job_status: "pending" });
      }
      if (key === "GET /api/me/sites/1/wordpress") {
        if (!wordpress) return send(200, { status: "not_installed" });
        if (++wordpressPolls > 1) {
          Object.assign(wordpress, { status: "installed", phase: 7, job_status: "succeeded" });
        }
        if (wordpress.update_job_id && ++wordpressUpdatePolls > 1) {
          Object.assign(wordpress, { update_status: "rolled_back", update_phase: 4, update_reason: "WordPress health check failed after the update" });
        }
        return send(200, wordpress);
      }
      if (key === "GET /api/me/sites/1/wordpress-versions") {
        return send(200, { installed_version: "7.1.6", available_version: "7.2", latest_version: "7.2", plugin_updates: 2, theme_updates: 0 });
      }
      if (key === "POST /api/me/sites/1/wordpress-password") {
        if (wordpress?.status !== "installed" || wordpressPasswordClaimed) {
          return send(404, { error: "Password is unavailable or has already been shown" });
        }
        wordpressPasswordClaimed = true;
        return send(200, { password: "fixture-wordpress-admin-secret" });
      }
      const input = request.postDataJSON();
      call.body = input;
      if (key === "POST /api/me/sites/1/wordpress/update") {
        Object.assign(wordpress, { update_job_id: 20, update_status: "running", update_phase: 3 });
        return send(202, { job_id: 20, job_status: "pending" });
      }
      wordpress = { job_id: 19, status: "installing", job_status: "running", phase: 4,
        version: "7.1.5", admin_user: input.admin_user };
      return send(202, { job_id: 19, job_status: "pending" });
    }
    if (phpMutation) {
      const input = request.postDataJSON();
      call.body = input;
      const php = data["GET /api/me/sites/1/php"];
      if (input.runtime_version) php.runtime_version = input.runtime_version;
      for (const [name, value] of Object.entries(input.settings || {})) {
        if (value === null) delete php.settings[name];
        else php.settings[name] = value;
      }
      return send(202, { job_id: 8, job_status: "queued" });
    }
    if (key === "GET /api/me/sites/1/logs") {
      const log = data[key].text;
      const grep = url.searchParams.get("grep");
      return send(200, { text: grep ? log.split("\n").filter((line) => line.includes(grep)).join("\n") : log });
    }
    if (envMutation) {
      const entries = data["GET /api/me/sites/1/env"].entries;
      const input = method === "DELETE" ? {} : request.postDataJSON();
      const name = input.name || url.pathname.split("/").at(-1);
      const index = entries.findIndex((entry) => entry.name === name);
      if (index >= 0) entries.splice(index, 1);
      if (method !== "DELETE") entries.push({ name, secret: input.secret, fingerprint: "abcdef012345",
        updated_at: "2026-01-02T12:00:00Z", ...(!input.secret && { value: input.value }) });
      return send(202, { job_id: completedJob.id });
    }
    if (keyRequest) {
      if (method === "GET") {
        return send(200, {
          ...keyFixture.config,
          available_scopes: role === "admin" ? keyFixture.adminScopes : keyFixture.customerScopes,
          items: keys,
        });
      }
      if (key === "POST /api/me/api-keys") {
        const { name, scopes, current_password: supplied } = request.postDataJSON();
        if (supplied !== password) return send(403, { error: "Current password is required" });
        const item = { ...keyFixture.items[0], name, scopes, id: 3, prefix: "mnopqrstuq", last_used_at: null, last_used_ip: "" };
        keys.unshift(item);
        return send(201, { item, secret: keyFixture.secret });
      }
      const id = Number(url.pathname.split("/").at(-1));
      for (const item of keys) {
        if (item.id === id || key === "POST /api/me/api-keys/revoke-all") item.status = "revoked";
      }
      return send(204);
    }
    if (key === "GET /api/me") return send(200, accounts[role].identity);
    if (key === "GET /api/me/profile") return send(200, accounts[role].profile);
    if (key === "GET /api/admin/jobs/7") return send(200, data["GET /api/admin/jobs"].jobs[0]);
    if (key === "GET /api/admin/jobs/8" || key === "GET /api/me/jobs/8") {
      removeDeletedResources();
      return send(200, completedJob);
    }
    if (key === "GET /api/admin/tenants/1/billing/outbox") return send(200, data["GET /api/admin/billing/outbox"]);
    if (key === "GET /api/me/backups" || key === "GET /api/admin/backups") {
      const otherTenant = url.searchParams.get("tenant_id") === "2";
      const target = url.searchParams.get("target");
      if (target) return send(200, target === "local" && !otherTenant ? data.snapshots : { snapshots: [] });
      if (otherTenant) return send(200, { enabled: true, runs: [], assets: [], mailboxes: [] });
      if (url.searchParams.has("tenant_id")) return send(200, data["GET /api/me/backups"]);
    }
    if (key.endsWith("/billing/usage") && Object.hasOwn(data, key)) {
      return send(200, { ...data[key], from: url.searchParams.get("from"), to: url.searchParams.get("to") });
    }
    if (Object.hasOwn(data, key)) return send(200, data[key]);

    if (key === "POST /api/auth/logout") role = null;
    if (key === "POST /api/admin/impersonation/stop") {
      role = "admin";
      return send(200, { status: "impersonation_ended", csrf_token: csrf, tenant_id: 1 });
    }
    if (template === "DELETE /api/me/sites/:id") {
      deletions.push({ key: "GET /api/me/sites", field: "items", id: Number(url.pathname.split("/").at(-1)) });
    }
    if (key === "DELETE /api/me/databases") {
      deletions.push({ key: "GET /api/me/databases", field: "databases", id: Number(url.searchParams.get("database_id")) });
    }
    const [status, body] = mutation;
    if (key.endsWith("/deploy-credential") || key.endsWith("/deploy-webhook")) {
      const { secret: omitted, ...visible } = body;
      data[`GET ${url.pathname}`] = visible;
    }
    if (key.endsWith("/deployments") || key.endsWith("/rollback")) call.body = request.postDataJSON();
    return send(status, status === 202 ? { job_id: completedJob.id, job_status: "pending", ...body } : body);
  });

  return { calls, assertClean() {
    expect(unmocked, "Unmocked API requests").toEqual([]);
    expect(violations, "API contract violations").toEqual([]);
  } };
}

export const test = base.extend({
  apiMock: async ({ page }, use) => {
    const mocks = [];
    await use(async (role, options) => {
      const mock = await mockApi(page, role, options);
      mocks.push(mock);
      return mock;
    });
    for (const mock of mocks) mock.assertClean();
  },
});
