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
          } else if (tab === "WordPress") {
            await expect(page.getByRole("button", { name: "Install WordPress" })).toBeVisible();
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

for (const theme of ["light", "dark"]) {
  test(`/sites/domains?site=1 meets WCAG 2.1 A/AA in ${theme}`, async ({ page, apiMock }, testInfo) => {
    await apiMock("client");
    await page.addInitScript((mode) => localStorage.setItem("hostkit-theme", mode), theme);
    await page.goto("/sites/domains?site=1");
    await expect(page.locator("main h1")).toHaveText("fixture-site");
    for (const tab of ["Files", "WordPress", "Advanced"]) {
      await page.getByRole("tab", { name: tab, exact: true }).click();
      if (tab === "Files") await expect(page.getByRole("region", { name: "Site files" })).toBeVisible();
      if (tab === "WordPress") await expect(page.getByRole("button", { name: "Install WordPress" })).toBeVisible();
      if (tab === "Advanced") {
        await page.getByRole("tab", { name: "Environment", exact: true }).click();
        await expect(page.getByRole("region", { name: "Environment variables" })).toBeVisible();
        await page.getByRole("tab", { name: "PHP", exact: true }).click();
        await expect(page.getByLabel("PHP version")).toBeVisible();
        await page.getByRole("tab", { name: "Logs", exact: true }).click();
        await expect(page.getByRole("region", { name: "Site logs" })).toBeVisible();
      }
      const { violations } = await new AxeBuilder({ page }).withTags(["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"]).analyze();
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
