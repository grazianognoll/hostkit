import AxeBuilder from "@axe-core/playwright";
import { expect } from "@playwright/test";
import { test } from "./mock-api.mjs";
import { routes } from "./routes.mjs";

for (const { url, heading, role, tabs } of routes) {
  for (const theme of ["light", "dark"]) {
    test(`${url} meets WCAG 2.1 A/AA in ${theme}`, async ({ page, apiMock }, testInfo) => {
      await apiMock(role);
      await page.addInitScript((mode) => localStorage.setItem("hostkit-theme", mode), theme);
      await page.goto(url);
      await expect(page.locator("main h1")).toHaveText(heading);
      await expect(page.locator("html")).toHaveAttribute("data-theme", theme);
      await page.waitForLoadState("networkidle");
      await expect(page.locator(".ui-skeleton:visible")).toHaveCount(0);

      for (const tab of [null, ...tabs]) {
        if (tab) {
          await page.getByRole("tab", { name: tab, exact: true }).click();
          if (tab === "Files") {
            await expect(page.getByRole("region", { name: "Site files" })).toBeVisible();
          } else if (tab === "Environment") {
            await expect(page.getByRole("region", { name: "Environment variables" })).toBeVisible();
          } else if (tab === "PHP") {
            await expect(page.getByLabel("PHP version")).toBeVisible();
          } else if (tab === "WordPress") {
            await expect(page.getByRole("button", { name: "Install WordPress" })).toBeVisible();
          } else if (tab === "Logs") {
            await expect(page.getByRole("region", { name: "Site logs" })).toBeVisible();
          } else if (tab === "Cron jobs") {
            await expect(page.getByRole("region", { name: "Cron jobs" })).toBeVisible();
          } else {
            await expect(page.getByRole("region", { name: "Deployments" })).toBeVisible();
            await page.getByRole("button", { name: "View logs for deployment 8" }).click();
            await expect(page.getByRole("region", { name: "Deployment logs" })).toContainText("Release activated.");
          }
        }
        const { violations } = await new AxeBuilder({ page })
          .withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"])
          .analyze();
        if (violations.length) {
          await testInfo.attach("axe violations", {
            body: JSON.stringify(violations, null, 2), contentType: "application/json",
          });
        }
        expect(violations.map(({ id, impact, nodes }) => ({
          id, impact, targets: nodes.map(({ target, failureSummary }) => ({ target, failureSummary })),
        }))).toEqual([]);
      }
    });
  }
}
