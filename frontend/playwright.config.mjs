import { defineConfig } from "@playwright/test";

const baseURL = "http://127.0.0.1:3111";

export default defineConfig({
  testDir: "./e2e",
  fullyParallel: true,
  workers: 2,
  retries: process.env.CI ? 1 : 0,
  reporter: [["list"], ["html", { open: "never" }]],
  use: { baseURL, browserName: "chromium", trace: "on-first-retry" },
  projects: [
    { name: "desktop", use: { viewport: { width: 1440, height: 900 } } },
    { name: "mobile", use: { viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true } },
  ],
  webServer: {
    command: "npm start -- --port 3111 --hostname 127.0.0.1",
    url: baseURL,
    reuseExistingServer: false,
  },
});
