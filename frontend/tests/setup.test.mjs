import test from "node:test";
import assert from "node:assert/strict";
import { diskMiB, integrations, selectedValues, webhookURL } from "../lib/setup.mjs";

test("setup converts fractional GB to whole MiB", () => {
  assert.equal(diskMiB("10"), 10240);
  assert.equal(diskMiB("1.5"), 1536);
  assert.equal(diskMiB("0.1"), 102);
});

test("only opted-in integrations submit fields, including after switching one off", () => {
  assert.equal(integrations.length, 5);
  const values = { STRIPE_SECRET_KEY: "draft", HOSTKIT_SMTP_HOST: "smtp.example.org", HOSTKIT_SMTP_PASSWORD: "" };
  assert.deepEqual(selectedValues({}, values), {});
  assert.deepEqual(selectedValues({ smtp: true, stripe: false }, values), { HOSTKIT_SMTP_HOST: "smtp.example.org" });
});

test("Stripe webhook uses the panel and backend route", () => {
  assert.equal(webhookURL("panel.example.org"), "https://panel.example.org/api/billing/stripe/webhook");
  assert.equal(webhookURL("::1"), "https://[::1]/api/billing/stripe/webhook");
});
