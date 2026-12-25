import { expect } from "@playwright/test";
import { test } from "./mock-api.mjs";

test("edits a site file, uploads a file and confirms its deletion", async ({ page, apiMock }) => {
  const mock = await apiMock("client");
  await page.goto("/sites/domains?site=1");
  await page.getByRole("tab", { name: "Files" }).click();
  await page.getByRole("button", { name: "Edit index.html" }).click();
  const editor = page.getByRole("textbox", { name: "index.html" });
  await expect(editor).toHaveValue("hello\n");
  await editor.fill("updated\n");
  await page.getByRole("button", { name: "Save" }).click();
  await expect(editor).toHaveCount(0);
  await page.getByLabel("Upload files").setInputFiles({
    name: "test.txt", mimeType: "text/plain", buffer: Buffer.from("contents"),
  });
  await page.getByRole("button", { name: "Delete test.txt" }).click();
  const confirmation = page.getByRole("dialog", { name: "Delete entry?" });
  await confirmation.getByRole("button", { name: "Delete", exact: true }).click();
  await expect(page.getByRole("button", { name: "Delete test.txt" })).toHaveCount(0);
  expect(mock.calls.filter(({ body }) => ["edit", "upload", "delete"].includes(body?.operation)).map(({ body }) => body)).toEqual([
    { operation: "edit", path: "index.html", data: "dXBkYXRlZAo=" },
    { operation: "upload", path: "test.txt", data: "Y29udGVudHM=" },
    { operation: "delete", path: "test.txt", confirm: true },
  ]);
});
