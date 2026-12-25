import { expect } from "@playwright/test";
import { test } from "./mock-api.mjs";

test("queues a Git release, checks logs and rolls back", async ({ page, apiMock }) => {
  const mock = await apiMock("client");
  await page.goto("/sites/domains?site=1");
  await page.getByRole("tab", { name: "Deploy" }).click();
  await page.getByRole("region", { name: "Deploy from Git" }).getByRole("textbox", { name: "Repository URL" }).fill("https://git.example.com/team/site.git");
  await page.getByRole("region", { name: "Deploy from Git" }).getByRole("textbox", { name: "Branch, tag, or commit" }).fill("production");
  await page.getByLabel("Build preset").selectOption("npm");
  await page.getByRole("button", { name: "Deploy from Git" }).click();
  await expect(page.getByRole("region", { name: "Deployment logs" })).toContainText("Release activated.");
  await page.getByRole("button", { name: "Roll back to release 1" }).click();
  await page.getByRole("dialog", { name: "Roll back release?" }).getByRole("button", { name: "Activate release" }).click();
  await expect.poll(() => mock.calls.filter(({ method, path }) => method === "POST" && /\/(?:deployments|rollback)$/.test(path))
    .map(({ body }) => body)).toEqual([
    { source: { type: "git", url: "https://git.example.com/team/site.git", ref: "production" }, build_preset: "npm" },
    { release: 1 },
  ]);
});

test("shows the deploy public key and displays the webhook secret only on issue", async ({ page, apiMock }) => {
  await apiMock("client");
  await page.goto("/sites/domains?site=1");
  await page.getByRole("tab", { name: "Deploy" }).click();
  await page.getByRole("tabpanel", { name: "Deploy" }).getByText("Advanced", { exact: true }).click();
  await page.getByLabel("Credential repository URL").fill("git@git.example.com:team/site.git");
  await page.getByRole("button", { name: "Generate deploy key" }).click();
  await expect(page.getByRole("button", { name: "Copy deploy key" })).toBeVisible();
  await page.getByLabel("Webhook repository URL").fill("https://git.example.com/team/site.git");
  await page.getByRole("button", { name: "Enable webhook" }).click();
  await expect(page.getByRole("button", { name: "Copy webhook URL" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Copy webhook secret" })).toBeVisible();
  await page.reload();
  await page.getByRole("tab", { name: "Deploy" }).click();
  await page.getByRole("tabpanel", { name: "Deploy" }).getByText("Advanced", { exact: true }).click();
  await expect(page.getByRole("button", { name: "Copy webhook URL" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Copy webhook secret" })).toHaveCount(0);
});
