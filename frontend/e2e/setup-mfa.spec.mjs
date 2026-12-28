import { expect } from "@playwright/test";
import { test, credentials } from "./mock-api.mjs";

async function intercept(page, pattern, respond) {
  await page.route(pattern, async (route) => {
    const request = route.request();
    const headers = {
      "Access-Control-Allow-Origin": new URL(page.url()).origin,
      "Access-Control-Allow-Credentials": "true",
      "Access-Control-Allow-Methods": "GET, POST, PATCH, OPTIONS",
      "Access-Control-Allow-Headers": "Content-Type, X-CSRF-Token, X-Setup-Token",
    };
    if (request.method() === "OPTIONS") return route.fulfill({ headers, status: 204 });
    const [status, json] = respond(new URL(request.url()).pathname, request.postDataJSON(), request);
    return route.fulfill({ status, json, headers });
  });
}

test("setup offers opt-in integrations and skips drafts before mandatory enrollment", async ({ page, apiMock }) => {
  await apiMock(null);
  const calls = {};
  await intercept(page, "**/api/setup/**", (path, body) => {
    const step = path.split("/").pop();
    (calls[step] ??= []).push(body);
    if (step === "status") return [200, { required: true }];
    if (step === "complete") return [403, { code: "mfa_enrollment_required", csrf_token: "enroll" }];
    return [200, { ok: true }];
  });
  await page.goto("/setup#token=fixture");
  await expect(page.getByLabel(/Setup token/)).toHaveValue("fixture");
  await page.getByText("Unlock setup").click();
  await page.getByLabel(/Administrator email/).fill("owner@example.com");
  await page.getByLabel(/^Password\b/).fill("CorrectHorse1");
  await page.getByLabel(/^Confirm password/).fill("CorrectHorse1");
  const policy = page.getByRole("switch", { name: "Require 2FA for administrators" });
  await expect(policy).not.toBeChecked();
  await policy.click();
  const next = page.getByRole("button", { name: "Continue" });
  await next.click();
  await page.getByText("Back", { exact: true }).click();
  await expect(policy).toBeChecked();
  await next.click();
  await page.getByLabel(/Panel hostname/).fill("panel.example.com");
  const disk = page.getByLabel(/Default disk limit/);
  await expect(disk).toBeHidden();
  await page.getByText("Advanced defaults").click();
  await disk.fill("12.5");
  await next.click();
  const skip = page.getByRole("button", { name: "Skip & finish setup" });
  await expect(skip).toBeInViewport();
  expect(calls.admin).toHaveLength(1);
  expect(calls.admin[0].require_admin_mfa).toBe(true);
  expect(calls.server[0].max_disk_mb).toBe(12800);
  await expect(page.getByRole("switch", { checked: false })).toHaveCount(6);
  await expect(page.getByRole("button", { name: /^Test / })).toHaveCount(0);
  for (const [name, label] of [["System email", "SMTP"], ["Customer email", "hostnames"], ["Automatic DNS", "Cloudflare"], ["Paid plans", "Stripe"], ["Offsite", "S3"]]) {
    const toggle = page.getByRole("switch", { name: new RegExp(name) });
    await toggle.click();
    const button = page.getByRole("button", { name: "Test " + label });
    await expect(button).toBeVisible();
    if (label === "Stripe") await expect(page.getByText("https://panel.example.com/api/billing/stripe/webhook")).toBeVisible();
    if (label === "Cloudflare") {
      await page.getByLabel(/API token/).fill("draft");
      await button.click();
      await expect(page.getByText("Connection succeeded.")).toBeVisible();
    }
    await toggle.click();
    await expect(button).toHaveCount(0);
  }
  await skip.click();
  await expect(page).toHaveURL("/mfa/totp");
  expect(calls.integrations).toEqual([{ signup_enabled: false, signup_allow_free: true }]);
  await intercept(page, "**/api/auth/mfa/totp/enroll", () => [200, { factor_id: 1, secret: "JBSWY3DPEHPK3PXP", otpauth_url: "otpauth://totp/HostKit?secret=JBSWY3DPEHPK3PXP" }]);
  await page.getByRole("button", { name: "Authenticator app" }).click();
  await expect(page.getByRole("img", { name: "Authenticator setup QR code" })).toBeVisible();
  await page.getByText("Enter the setup key manually").click();
  await expect(page.getByText("JBSWY3DPEHPK3PXP")).toBeVisible();
});

test("Platform settings can turn mandatory MFA on and off", async ({ page, apiMock }) => {
  await apiMock("admin");
  let required = false;
  await intercept(page, "**/api/admin/settings", (path, body) => {
    if (body) required = body.require_admin_mfa;
    return [200, { require_admin_mfa: required }];
  });
  await page.goto("/admin/settings");
  for (const expected of [true, false]) {
    await page.waitForLoadState("networkidle");
    await page.getByRole("tab", { name: "Security" }).click();
    const policy = page.getByRole("switch", { name: "Require 2FA for administrators" });
    await expect(policy).toBeChecked({ checked: !expected });
    await policy.click();
    await page.getByText("Save security settings").click();
    await expect(page.getByText("Security settings saved.")).toBeVisible();
    expect(required).toBe(expected);
    await page.reload();
  }
});

test("a virtual USB security key enrolls and completes a password challenge", async ({ page, apiMock }) => {
  await apiMock("admin", { host: "localhost" });
  const cdp = await page.context().newCDPSession(page);
  await cdp.send("WebAuthn.enable");
  await cdp.send("WebAuthn.addVirtualAuthenticator", { options: {
    protocol: "ctap2", transport: "usb", hasUserVerification: true, isUserVerified: true, automaticPresenceSimulation: true,
  } });
  let id, assertion;
  const challenge = Buffer.from("HostKit browser test challenge").toString("base64url");
  await intercept(page, "**/api/auth/mfa/passkey/register/*", (path, body) => {
    if (path.endsWith("/begin")) return [200, { public_key: { challenge, rp: { name: "HostKit" },
      user: { id: "MQ", name: "admin", displayName: "Administrator" }, pubKeyCredParams: [{ type: "public-key", alg: -7 }] } }];
    id = body.credential.rawId;
    return [200, { status: "enabled" }];
  });
  await intercept(page, "**/api/auth/login", () => id ? [200, { mfa_required: true, methods: ["passkey", "totp"],
    mfa_ticket: "pending", passkey_options: { publicKey: { challenge, allowCredentials: [{ type: "public-key", id }] } } }]
    : [403, { code: "mfa_enrollment_required", csrf_token: "enroll" }]);
  await intercept(page, "**/api/auth/login/passkey/finish", (path, body) => {
    assertion = body;
    return [200, { csrf_token: "fixture-csrf", user: { role: "admin" } }];
  });
  async function login() {
    await page.waitForLoadState("networkidle");
    await page.getByLabel("Username").fill(credentials.admin.username);
    await page.getByLabel(/^Password\b/).fill(credentials.admin.password);
    await page.getByRole("button", { name: "Sign in", exact: true }).click();
  }
  await page.goto(`http://localhost:${process.env.HOSTKIT_E2E_PORT ?? 3111}/login`);
  await login();
  await page.getByRole("button", { name: "Passkey / Security Key" }).click();
  await page.getByText("Continue to sign in").click({ timeout: 6000 });
  await login();
  await expect(page.getByLabel(/Authenticator code/)).toBeVisible();
  await page.getByText("Use a passkey or security key").click();
  await expect(page).toHaveURL(/\/admin\/dashboard$/);
  expect(assertion.mfa_ticket).toBe("pending");
  expect(assertion.credential.rawId).toBe(id);
  expect(assertion.credential.response.signature).toBeTruthy();
});
