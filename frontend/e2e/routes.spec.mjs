import { readdirSync } from "node:fs";
import { sep } from "node:path";
import { expect } from "@playwright/test";
import { test } from "./mock-api.mjs";
import { routes } from "./routes.mjs";

test("every app page has a route case", () => {
  const pages = readdirSync(new URL("../app", import.meta.url), { recursive: true })
    .map((file) => file.split(sep).join("/"))
    .filter((file) => file === "page.js" || file.endsWith("/page.js"))
    .map((file) => "/" + file.replace(/(?:\/|^)page\.js$/, ""));
  expect(routes.map(({ pattern }) => pattern).sort()).toEqual(pages.sort());
});

for (const { url, heading, role } of routes) {
  test(`${url} has a usable page shell`, async ({ page, apiMock, viewport }) => {
    const errors = [];
    page.on("console", (message) => { if (message.type() === "error") errors.push(message.text()); });
    page.on("pageerror", (error) => errors.push(error.message));
    await apiMock(role);
    const response = await page.goto(url);
    expect(response?.ok()).toBe(true);
    const headers = response.headers();
    expect(headers["x-powered-by"]).toBeUndefined();
    expect(headers["x-frame-options"]).toBe("DENY");
    expect(headers["x-content-type-options"]).toBe("nosniff");
    expect(headers["referrer-policy"]).toBe("strict-origin-when-cross-origin");
    expect(headers["permissions-policy"]).toContain("camera=()");
    expect(headers["content-security-policy"]).toContain("frame-ancestors 'none'");
    await expect(page).toHaveURL(url);
    const main = page.locator("main");
    await expect(main.locator("h1")).toHaveText(heading);
    await expect(main.locator("h1")).toBeVisible();
    await page.waitForLoadState("networkidle");
    await expect(page.locator(".ui-skeleton:visible")).toHaveCount(0);
    await expect(main).toHaveCount(1);
    if (!role || url.startsWith("/mfa/")) await expect(page).toHaveTitle(`${heading} · HostKit`);
    expect(await page.evaluate(() => innerWidth)).toBe(viewport.width);
    expect(await page.evaluate(() => document.documentElement.scrollWidth - innerWidth)).toBeLessThanOrEqual(0);
    const skip = page.getByRole("link", { name: "Skip to content" });
    await page.keyboard.press("Tab");
    await expect(skip).toBeFocused();
    await expect(skip).toBeInViewport();
    await page.keyboard.press("Enter");
    await expect(main).toBeFocused();
    expect(errors).toEqual([]);
  });
}
