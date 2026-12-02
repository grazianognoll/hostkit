import AxeBuilder from "@axe-core/playwright";
import { expect } from "@playwright/test";
import { test } from "./mock-api.mjs";

test("a customer can manage a site cron job and read its last output", async ({ page, apiMock }) => {
  await apiMock("client");
  await page.goto("/cron");
  await expect(page.getByRole("region", { name: "Cron jobs" })).toContainText("@hourly");
  await page.getByRole("button", { name: "Create cron job" }).click();
  const form = page.getByRole("dialog", { name: "Create cron job" });
  await form.getByLabel("Runtime site").selectOption("1");
  await form.getByLabel("Schedule").fill("*/15 * * * *");
  await form.getByLabel("Command").fill("php refresh.php");
  const { violations } = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"]).analyze();
  expect(violations).toEqual([]);
  await form.getByRole("button", { name: "Save cron job" }).click();

  const row = page.getByRole("row").filter({ hasText: "*/15 * * * *" });
  await expect(row).toContainText("fixture-site");
  await row.getByRole("button", { name: "Edit cron job 8" }).click();
  const edit = page.getByRole("dialog", { name: "Edit cron job" });
  await expect(edit.getByLabel("Command")).toHaveValue("php refresh.php");
  await edit.getByLabel("Schedule").fill("@daily");
  await edit.getByRole("button", { name: "Save cron job" }).click();

  const updated = page.getByRole("row").filter({ hasText: "@daily" });
  await updated.getByRole("button", { name: "Disable cron job 8" }).click();
  await expect(updated.getByRole("button", { name: "Run now for cron job 8" })).toBeDisabled();
  await updated.getByRole("button", { name: "Enable cron job 8" }).click();
  await updated.getByRole("button", { name: "Run now for cron job 8" }).click();
  await updated.getByRole("button", { name: "View output for cron job 8" }).click();
  const output = page.getByRole("dialog", { name: "Last run for cron job #8" });
  await expect(output.getByLabel("Last run output")).toHaveText("Command complete");
  await output.getByRole("button", { name: "Close dialog" }).click();
  await updated.getByRole("button", { name: "Delete cron job 8" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "Delete job" }).click();
  await expect(updated).toHaveCount(0);
});
