import { expect } from "@playwright/test";
import { test } from "./mock-api.mjs";

test("requests a reset and redeems an emailed link", async ({ page, apiMock }) => {
  await apiMock(null);
  await page.goto("/login");
  await page.getByRole("link", { name: "Forgot password?" }).click();
  await expect(page).toHaveURL("/auth/forgot-password");
  await page.waitForLoadState("networkidle");
  await page.getByLabel("Username").fill("customer");
  await page.getByRole("button", { name: "Request reset link" }).click();
  await expect(page.getByText("If this account can receive password reset emails")).toBeVisible();

  await page.goto("/auth/reset-password#token=email-fixture");
  await expect(page.getByLabel("Reset token")).toHaveValue("email-fixture");
  await expect(page).toHaveURL(/\/auth\/reset-password$/);
  await page.getByLabel(/^New password/).fill("new-fixture-password");
  await page.getByLabel(/^Confirm new password/).fill("new-fixture-password");
  await page.getByRole("button", { name: "Reset password" }).click();
  await expect(page.getByText("Your password has been reset.")).toBeVisible();
});

test("saves and reloads optional preferences", async ({ page, apiMock }) => {
  await apiMock("client");
  await page.goto("/settings/notifications");
  await page.getByLabel("Quota warnings").uncheck();
  await page.getByRole("button", { name: "Save preferences" }).click();
  await expect(page.getByText("Preferences saved.")).toBeVisible();
  await page.reload();
  await expect(page.getByLabel("Quota warnings")).not.toBeChecked();
  await expect(page.getByLabel("TLS certificate expiry")).toBeChecked();
});

test("shows recent deliveries and records a test email", async ({ page, apiMock }) => {
  await apiMock("admin");
  await page.goto("/admin/notifications");
  await expect(page.getByText("customer@example.test")).toBeVisible();
  await page.getByLabel("Test recipient").fill("operator@example.test");
  await page.getByRole("button", { name: "Send test email" }).click();
  await expect(page.getByText("Test recorded.")).toBeVisible();
  await expect(page.getByRole("row").filter({ hasText: "operator@example.test" })).toContainText("pending");
});
