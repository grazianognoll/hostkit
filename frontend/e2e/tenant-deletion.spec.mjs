import AxeBuilder from "@axe-core/playwright";
import { expect } from "@playwright/test";
import { test } from "./mock-api.mjs";

test("admin previews, confirms the exact name, and retries customer deletion", async ({ page, apiMock }) => {
  await apiMock("admin");
  await page.goto("/admin/tenants/1");
  await page.getByRole("button", { name: "Preview deletion" }).click();
  await page.getByText("sites (1)", { exact: true }).click();
  await expect(page.getByText("Main website")).toBeVisible();
  await expect(page.getByText("cron jobs (1)", { exact: true })).toBeVisible();
  await expect(page.getByText("pending notifications (1)", { exact: true })).toBeVisible();
  const typed = page.getByLabel("Customer name");
  const remove = page.getByRole("button", { name: "Delete customer", exact: true });
  await typed.fill("fixture agency");
  await expect(remove).toBeDisabled();
  await page.getByRole("combobox", { name: "Backups", exact: true }).selectOption("purge");
  expect((await new AxeBuilder({ page }).analyze()).violations).toEqual([]);
  await typed.fill("Fixture agency");
  const request = page.waitForRequest((req) => req.method() === "POST" && req.url().endsWith("/deletion"));
  await remove.click();
  expect((await request).postDataJSON()).toEqual({ confirm: true, name: "Fixture agency", backups: "purge" });
  await expect(page.getByRole("alert").filter({ hasText: "Deletion stopped at mail" })).toBeVisible();
  await expect(page.getByRole("combobox", { name: "Backups", exact: true })).toBeDisabled();
  await typed.fill("Fixture agency");
  await page.getByRole("button", { name: "Retry deletion" }).click();
  await expect(page.getByText("Deleted", { exact: true }).first()).toBeVisible();
});
