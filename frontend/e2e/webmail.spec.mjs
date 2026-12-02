import { expect } from "@playwright/test";
import { test } from "./mock-api.mjs";

for (const { url, role, link, ready } of [
  { url: "/mail/domains", role: "client", link: "https://webmail.example.test", ready: "fixture.example.test" },
  { url: "/mail/mailboxes", role: "client", link: "https://webmail.example.test", ready: "hello@fixture.example.test" },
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
