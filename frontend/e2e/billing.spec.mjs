import AxeBuilder from "@axe-core/playwright";
import { expect } from "@playwright/test";
import { test } from "./mock-api.mjs";

async function checkAccessibility(page) {
  const { violations } = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"]).analyze();
  expect(violations).toEqual([]);
}

test("My Billing shows invoice links, VAT ID and active discount", async ({ page, apiMock }) => {
  await apiMock("client");
  await page.goto("/billing");
  const invoice = page.getByRole("row").filter({ hasText: "HK-100" });
  await expect(invoice).toContainText("paid", { ignoreCase: true });
  await expect(invoice.getByRole("link", { name: "View invoice" })).toHaveAttribute("href", "https://invoice.stripe.com/i/fixture");
  await expect(invoice.getByRole("link", { name: "PDF" })).toHaveAttribute("href", "https://pay.stripe.com/invoice/fixture/pdf");
  await expect(page.getByText("DE123456789", { exact: false })).toBeVisible();
  await expect(page.getByText("Launch · 10% off")).toBeVisible();
  await checkAccessibility(page);
});

test("Admin Billing filters invoices and confirms a subscription coupon", async ({ page, apiMock }) => {
  const mock = await apiMock("admin");
  await page.goto("/admin/billing");
  await expect(page.getByRole("row").filter({ hasText: "LAUNCH10" })).toBeVisible();
  await page.getByRole("combobox", { name: "Customer" }).selectOption("1");
  await expect(page.getByRole("row").filter({ hasText: "HK-100" })).toBeVisible();
  await page.getByRole("button", { name: "Resync invoices from Stripe" }).click();
  await expect(page.getByText("Invoices synced", { exact: true })).toBeVisible();
  await page.getByLabel("Coupon ID to apply").fill("Launch");
  await page.getByRole("button", { name: "Apply coupon", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Apply coupon to subscription?" });
  await expect(dialog).toContainText("Launch");
  await checkAccessibility(page);
  await dialog.getByRole("button", { name: "Apply coupon" }).click();
  await expect(page.getByText("Coupon applied", { exact: true })).toBeVisible();
  expect(mock.calls.find(({ path }) => path.endsWith("/apply-coupon"))?.body).toEqual({ coupon_id: "Launch", confirm: true });
});

test("an admin can create a coupon and promotion code and confirm archival", async ({ page, apiMock }) => {
  const mock = await apiMock("admin");
  await page.goto("/admin/billing");
  const coupons = page.locator("section").filter({ has: page.getByRole("heading", { name: "Coupons", exact: true }) });
  await coupons.getByLabel("Coupon name").fill("New offer");
  await coupons.getByLabel("Percent off", { exact: false }).fill("12.5");
  await coupons.getByLabel("Restrict to plan IDs").fill("2, 3");
  await coupons.getByRole("button", { name: "Create coupon" }).click();
  await expect(page.getByText("Created coupon", { exact: true })).toBeVisible();
  expect(mock.calls.find(({ method, path }) => method === "POST" && path.endsWith("/coupons"))?.body)
    .toMatchObject({ name: "New offer", percent_off: 12.5, plan_ids: ["2", "3"] });

  const promotions = page.locator("section").filter({ has: page.getByRole("heading", { name: "Promotion codes", exact: true }) });
  await promotions.getByLabel("Coupon ID").fill("NewCoupon");
  await promotions.getByLabel("Customer-facing code").fill("NEW12");
  await promotions.getByRole("button", { name: "Create promotion code" }).click();
  await expect(page.getByText("Created promotion code", { exact: true })).toBeVisible();
  expect(mock.calls.find(({ method, path }) => method === "POST" && path.endsWith("/promotion-codes"))?.body)
    .toMatchObject({ coupon_id: "NewCoupon", code: "NEW12" });

  await coupons.getByRole("button", { name: "Archive Launch" }).click();
  await page.getByRole("dialog", { name: "Archive coupon?" }).getByRole("button", { name: "Archive" }).click();
  await expect(page.getByText("Archived", { exact: true })).toBeVisible();
  expect(mock.calls.find(({ path }) => path.endsWith("/coupons/archive"))?.body).toEqual({ id: "Launch", confirm: true });
});

test("disabled billing displays the plan and hides Stripe controls", async ({ page, apiMock }) => {
  const mock = await apiMock("client", { stripeBilling: false });
  await page.goto("/billing");
  await expect(page.getByRole("heading", { name: "Starter" })).toBeVisible();
  await expect(page.getByRole("heading", { name: "Invoices", exact: true })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "Manage billing details and subscription" })).toHaveCount(0);
  expect(mock.calls.some(({ path }) => path.endsWith("/billing/invoices") || path.endsWith("/billing/details"))).toBe(false);
});
