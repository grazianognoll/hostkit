import AxeBuilder from "@axe-core/playwright";
import { expect } from "@playwright/test";
import { test } from "./mock-api.mjs";

test("installs WordPress with explicit replacement and claims the password once", async ({ page, apiMock }) => {
  const mock = await apiMock("client");
  await page.goto("/sites/domains?site=1");
  await page.getByRole("tab", { name: "WordPress" }).click();
  await page.getByLabel("Site title").fill("Summer's blog");
  await page.getByLabel("Administrator username").fill("blog-admin");
  await page.getByLabel("Administrator email").fill("owner+blog@example.test");
  await page.getByLabel("Locale").fill("fr_FR");
  await page.getByLabel("Replace a non-empty webroot").check();
  await page.getByRole("button", { name: "Install WordPress" }).click();
  const dialog = page.getByRole("dialog", { name: "Replace existing website files?" });
  await expect(dialog).toBeVisible();
  expect(mock.calls.some(({ path, method }) => path.endsWith("/wordpress") && method === "POST")).toBe(false);
  await dialog.getByRole("button", { name: "Replace and install" }).click();
  await expect(page.getByRole("progressbar", { name: "WordPress installation progress" })).toBeVisible();
  await expect(page.getByText("WordPress 7.1.5 is installed.", { exact: false })).toBeVisible();
  await page.getByRole("button", { name: "Check for updates" }).click();
  await expect(page.getByText("WordPress 7.1.6 is installed.", { exact: false })).toBeVisible();
  await expect(page.getByText("WordPress 7.2 is available.", { exact: true })).toBeVisible();
  await expect(page.getByText("Plugin updates available: 2")).toBeVisible();
  await expect(page.getByText("Theme updates available: 0")).toBeVisible();
  expect((await new AxeBuilder({ page }).include('[role="tabpanel"]').analyze()).violations).toEqual([]);
  await page.getByRole("button", { name: "Show administrator password" }).click();
  await expect(page.getByText("fixture-wordpress-admin-secret", { exact: true })).toBeVisible();
  await page.getByRole("tab", { name: "Advanced", exact: true }).click();
  await page.getByRole("tab", { name: "PHP", exact: true }).click();
  await page.getByRole("tab", { name: "WordPress", exact: true }).click();
  await expect(page.getByText("fixture-wordpress-admin-secret", { exact: true })).toHaveCount(0);
  await page.getByRole("button", { name: "Show administrator password" }).click();
  await expect(page.getByText("Password is unavailable or has already been shown")).toBeVisible();
  expect(mock.calls.find(({ path, method }) => path.endsWith("/wordpress") && method === "POST").body).toEqual({
    title: "Summer's blog", admin_user: "blog-admin", admin_email: "owner+blog@example.test",
    locale: "fr_FR", confirm_overwrite: true,
  });
});

test("confirms a managed update and announces rollback", async ({ page, apiMock }) => {
  const mock = await apiMock("client");
  await page.goto("/sites/domains?site=1");
  await page.getByRole("tab", { name: "WordPress" }).click();
  await page.getByLabel("Site title").fill("Test blog");
  await page.getByLabel("Administrator username").fill("blog-admin");
  await page.getByLabel("Administrator email").fill("owner@example.test");
  await page.getByRole("button", { name: "Install WordPress" }).click();
  await page.getByLabel("Core update").selectOption("major");
  await page.getByLabel("Update all plugins").check();
  await page.getByRole("button", { name: "Update WordPress" }).click();
  const dialog = page.getByRole("dialog", { name: "Update WordPress?" });
  await expect(dialog).toBeVisible();
  expect(mock.calls.some(({ path }) => path.endsWith("/wordpress/update"))).toBe(false);
  expect((await new AxeBuilder({ page }).include('dialog[open]').analyze()).violations).toEqual([]);
  await dialog.getByRole("button", { name: "Update WordPress" }).click();
  await expect(page.getByRole("progressbar", { name: "WordPress update progress" })).toBeVisible();
  await expect(page.getByText("WordPress update rolled back. WordPress health check failed after the update")).toBeVisible();
  expect(mock.calls.find(({ path }) => path.endsWith("/wordpress/update")).body).toEqual({
    core: "major", plugins: true, themes: false, confirm: true,
  });
  expect((await new AxeBuilder({ page }).include('[role="tabpanel"]').analyze()).violations).toEqual([]);
});

test("creates, pushes, and deletes a staging clone with confirmation", async ({ page, apiMock }) => {
  const mock = await apiMock("client");
  await page.goto("/sites/domains?site=1");
  await page.getByRole("tab", { name: "WordPress" }).click();
  await page.getByLabel("Site title").fill("Test blog");
  await page.getByLabel("Administrator username").fill("blog-admin");
  await page.getByLabel("Administrator email").fill("owner@example.test");
  await page.getByRole("button", { name: "Install WordPress" }).click();
  await page.getByLabel("Staging hostname").fill("staging.example.test");
  await page.getByRole("button", { name: "Create staging" }).click();
  const create = page.getByRole("dialog", { name: "Create a staging clone?" });
  await expect(create).toBeVisible();
  expect(mock.calls.some(({path, method}) => method === "POST" && path.endsWith("/staging"))).toBe(false);
  await create.getByRole("button", { name: "Create clone" }).click();
  await expect(page.getByRole("progressbar", { name: "WordPress staging progress" })).toBeVisible();
  await expect(page.getByRole("link", { name: "staging.example.test" })).toBeVisible();
  await page.getByRole("button", { name: "Show staging HTTP password" }).click();
  await expect(page.getByText("fixture-staging-password", { exact: true })).toBeVisible();
  await page.getByLabel("Push scope").selectOption("database");
  await page.getByRole("button", { name: "Push staging to live" }).click();
  const push = page.getByRole("dialog", { name: "Push staging to live?" });
  const pushButton = push.getByRole("button", { name: "Push to live" });
  await expect(pushButton).toBeDisabled();
  await push.getByLabel("Confirm the name").fill("wrong site");
  await expect(pushButton).toBeDisabled();
  expect((await new AxeBuilder({ page }).include("dialog[open]").analyze()).violations).toEqual([]);
  await push.getByLabel("Confirm the name").fill("fixture-site");
  await pushButton.click();
  await expect(page.getByText("Staging pushed to live.")).toBeVisible();
  expect(mock.calls.find(({path}) => path.endsWith("/staging/push")).body).toEqual({
    confirm: true, name: "fixture-site", scope: "database",
  });
  await page.getByRole("button", { name: "Delete staging" }).click();
  const remove = page.getByRole("dialog", { name: "Delete staging?" });
  await remove.getByRole("button", { name: "Delete staging" }).click();
  await expect(page.getByLabel("Staging hostname")).toBeVisible();
  await expect(page.getByText("fixture-staging-password", { exact: true })).toHaveCount(0);
  expect((await new AxeBuilder({ page }).include('[role="tabpanel"]').analyze()).violations).toEqual([]);
});
