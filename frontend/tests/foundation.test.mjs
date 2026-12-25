import assert from "node:assert/strict";
import test from "node:test";
import { ApiError } from "../lib/api-error.mjs";
import { formatBytes, formatDate, formatMiB, formatMoney, pluralize } from "../lib/format.mjs";
import { canOpen, navigationFor } from "../lib/nav.mjs";
import { activityLabel, diskLevel, recentJobReferences } from "../lib/overview.mjs";
import { generatePassword, passwordError, passwordStrength } from "../lib/password.mjs";
import { loginDestination, safeRedirect } from "../lib/safe-redirect.mjs";
import { statusInfo } from "../lib/status.mjs";

test("byte and MiB formatters handle binary units and missing values", () => {
  const oneAndHalf = new Intl.NumberFormat().format(1.5);
  assert.equal(formatBytes(0), "0 B");
  assert.equal(formatBytes(1536), oneAndHalf + " KiB");
  assert.equal(formatBytes(1024 ** 3), "1 GiB");
  assert.equal(formatMiB(1.5), oneAndHalf + " MiB");
  for (const value of [null, undefined, -1, Infinity, NaN]) {
    assert.equal(formatBytes(value), "—");
    assert.equal(formatMiB(value), "—");
  }
});

test("dates format in absolute or relative form and money honors currency minor units", () => {
  const date = new Date("2026-01-02T03:04:00Z");
  assert.equal(formatDate(date), new Intl.DateTimeFormat(undefined, { dateStyle: "medium", timeStyle: "short" }).format(date));
  assert.equal(formatDate(date, { now: date.getTime() + 7200000, relative: true }),
    new Intl.RelativeTimeFormat(undefined, { numeric: "auto" }).format(-2, "hour"));
  assert.equal(formatDate("invalid"), "—");
  for (const [currency, input, total] of [["EUR", 1500, 15], ["JPY", 1500, 1500], ["KWD", 1500, 1.5]]) {
    assert.equal(formatMoney(input, currency), new Intl.NumberFormat(undefined, { style: "currency", currency }).format(total));
  }
  assert.equal(formatMoney(100, "bad currency"), "—");
  assert.equal(pluralize(1, "site"), "1 site");
  assert.equal(pluralize(0, "mailbox", "mailboxes"), "0 mailboxes");
});

test("status communicates progress, outcome, and unknown status in text and icon", () => {
  for (const state of ["provisioning", "pending", "queued", "running"]) {
    assert.deepEqual([statusInfo(state).tone, statusInfo(state).icon, statusInfo(state).busy], ["info", "spinner", true]);
  }
  for (const state of ["active", "succeeded", "verified", "live", "ok"]) assert.equal(statusInfo(state).tone, "success");
  for (const state of ["failed", "dead", "error"]) assert.equal(statusInfo(state).tone, "danger");
  assert.equal(statusInfo("stopped").tone, "warning");
  assert.equal(statusInfo("draft").label, "Not deployed");
  assert.equal(statusInfo("odd_state").label, "Odd state");
  assert.equal(statusInfo("constructor").tone, "neutral");
});

test("navigation and access distinguish customer, administrator, and impersonation", () => {
  function paths(role, impersonating) {
    return navigationFor(role, impersonating).flatMap(([, links]) => links.map(([, href]) => href));
  }
  assert.ok(paths("admin").includes("/admin/dashboard"));
  assert.ok(paths("client").includes("/mail/mailboxes"));
  assert.ok(!paths("client").includes("/mail/domains"));
  assert.ok(!paths("client").some((href) => href.startsWith("/admin/")));
  assert.ok(!paths("client").includes("/mail/domains/dns"));
  for (const href of ["/sites/domains", "/settings/access", "/settings/audit", "/mail/mailboxes", "/databases", "/billing"]) {
    assert.ok(!paths("admin").includes(href));
    assert.equal(canOpen(href, "admin"), false);
    assert.equal(canOpen(href, "admin", true), true);
  }
  assert.ok(!paths("admin").includes("/admin/notifications"));
  assert.ok(paths("admin").includes("/admin/health"));
  assert.ok(!paths("client").includes("/settings/notifications"));
  assert.ok(paths("reseller").includes("/reseller/customers"));
  assert.equal(canOpen("/admin/jobs", "admin"), true);
  assert.equal(canOpen("/cron", "client"), true);
  assert.equal(canOpen("/reseller/plans", "reseller"), true);
  assert.equal(canOpen("/settings/notifications", "admin", true), false);
  assert.deepEqual(paths("admin", true), paths("client").filter((href) => href !== "/settings/notifications"));
  assert.deepEqual(paths("client", true), paths("admin", true));
  assert.equal(canOpen("/admin/tenants/2", "client"), false);
  assert.equal(canOpen("/admin/tenants/2", "admin", true), false);
  assert.equal(canOpen("/settings/profile", "admin"), true);
});

test("password generation includes all character classes at supported lengths", () => {
  for (const length of [12, 24, 256]) {
    const value = generatePassword(length);
    assert.equal(value.length, length);
    for (const pattern of [/[a-z]/, /[A-Z]/, /[2-9]/, /[!@#$%^&*_+-]/]) assert.match(value, pattern);
  }
  assert.throws(() => generatePassword(8), RangeError);
  assert.equal(passwordStrength(""), "Empty");
  assert.equal(passwordStrength("aaaaaaaaaaaaaaaaaaaa"), "Weak");
  assert.equal(passwordStrength("Ax4!GfUs_4JZn5X$"), "Strong");
  assert.match(passwordError("short", "short"), /8/);
  assert.match(passwordError("password1", "password2"), /match/);
  assert.equal(passwordError("password1", "password1"), "");
});

test("login redirects accept local absolute paths and reject external or ambiguous destinations", () => {
  for (const value of ["//evil.com", "/\\evil.com", "javascript:alert(1)", "https://example.org/foo", "https://localhost:3000/",
    "/\nevil.com", "/start/..//evil.com", "/%2fevil.com", "/%5cevil.com", " /path", "settings/profile", undefined, ""]) assert.equal(safeRedirect(value), null);
  assert.equal(safeRedirect("/mail/domains/dns?domain_id=2#records"), "/mail/domains/dns?domain_id=2#records");
  assert.equal(loginDestination("//evil.com", "admin"), "/admin/dashboard");
  assert.equal(loginDestination("/login?next=%2F", "client"), "/");
  assert.equal(loginDestination("/settings/../login", "client"), "/");
  assert.equal(loginDestination("/settings/profile", "client"), "/settings/profile");
});

test("API errors preserve error codes and login challenge flags", () => {
  const payload = { error: "mfa required", code: "mfa_required", mfa_required: true };
  const error = new ApiError(401, payload);
  assert.equal(error.status, 401);
  assert.equal(error.message, payload.error);
  assert.equal(error.code, payload.code);
  assert.equal(error.payload.mfa_required, true);
  assert.equal(new ApiError(404, { error: {} }).message, "Request failed (HTTP 404).");
  assert.match(new ApiError(0).message, /Could not reach/);
});

test("overview derives only valid job references and warns near the measured quota", () => {
  const activity = [
    { Action: "me.database.queue", Target: "job:8" },
    { Action: "me.sites.deploy", Target: "site:2", Metadata: '{"job_id":9}' },
    { Action: "me.sites.start", Target: "site:3", Metadata: '{"job_id":8}' },
    { Action: "me.sites.delete", Target: "site:3", Metadata: "bad JSON" },
    { Action: "auth.login", Metadata: '{"job_id":7}' },
  ];
  assert.deepEqual(recentJobReferences(activity), [
    { id: 8, href: "/databases", label: "Database operation" },
    { id: 9, href: "/sites/domains", label: "Site deployment" },
  ]);
  assert.equal(recentJobReferences(activity, 1).length, 1);
  assert.deepEqual(recentJobReferences(activity, 0), []);
  assert.equal(activityLabel("auth.login"), "Signed in");
  assert.equal(diskLevel({ disk_bytes: 84, disk_limit_bytes: 100 }), undefined);
  assert.equal(diskLevel({ disk_bytes: 85, disk_limit_bytes: 100 }), "near");
  assert.equal(diskLevel({ disk_bytes: 100, disk_limit_bytes: 100 }), "limit");
  assert.equal(diskLevel({ disk_bytes: 100, disk_limit_bytes: 0 }), undefined);
});
