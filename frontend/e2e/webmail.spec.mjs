import { expect } from "@playwright/test";
import { test } from "./mock-api.mjs";

for (const { url, role, link, ready } of [
  { url: "/mail/domains", role: "client", link: "https://webmail.example.test", ready: "fixture.example.test" },
  { url: "/admin/dashboard", role: "admin", link: "https://mail.example.test/SOGo", ready: "Mail service" },
]) {
  for (const webmail of [true, false]) {
    test(`${url} ${webmail ? "offers" : "hides"} webmail`, async ({ page, apiMock }) => {
      await apiMock(role, { webmail });
      await page.goto(url);
      const main = page.getByRole("main");
      await expect(main.getByText(ready, { exact: true })).toBeVisible();
      const action = main.getByRole("link", { name: "Webmail", exact: true });
      if (webmail) {
        await expect(action).toHaveAttribute("href", link);
      } else {
        await expect(action).toHaveCount(0);
      }
    });
  }
}

for (const webmail of [true, false]) {
  test(`/mail/mailboxes ${webmail ? "offers" : "hides"} webmail`, async ({ page, apiMock }) => {
    const mock = await apiMock("client", { webmail });
    await page.goto("/mail/mailboxes");
    const main = page.getByRole("main");
    await expect(main.getByText("hello@fixture.example.test", { exact: true })).toBeVisible();
    const action = main.getByRole("button", { name: "Open Webmail", exact: true });
    if (!webmail) {
      await expect(action).toHaveCount(0);
      return;
    }
    await expect(action).toBeVisible();
    const popupPromise = page.waitForEvent("popup");
    await action.click();
    const popup = await popupPromise;
    const dialog = page.getByRole("dialog", { name: "Open webmail" });
    await expect(dialog).toBeVisible();
    await expect(dialog.getByText("hello@fixture.example.test")).toBeVisible();
    expect(mock.calls.some((call) => call.method === "POST" && call.path === "/api/me/mailcow/webmail")).toBeTruthy();
    await popup.close();
  });
}
