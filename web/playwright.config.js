import { defineConfig, devices } from "@playwright/test";
import { tmpdir } from "node:os";
import { join } from "node:path";

export default defineConfig({
  testDir: "./e2e",
  globalSetup: "./e2e/build.js",
  outputDir: join(tmpdir(), "bonito-e2e"),
  workers: 1,
  timeout: 30_000,
  expect: { timeout: 5_000 },
  reporter: "list",
  use: { screenshot: "only-on-failure", trace: "off" },
  projects: [
    { name: "chromium", use: { ...devices["Desktop Chrome"], channel: process.env.BONITO_CHROME_CHANNEL } },
    { name: "webkit", use: devices["Desktop Safari"] },
  ],
});
