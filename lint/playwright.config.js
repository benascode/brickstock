import { defineConfig } from "@playwright/test";

export default defineConfig({
  testMatch: "*.spec.js",
  outputDir: "results/tests",
  reporter: "list",
  timeout: 60_000,
  expect: { timeout: 12_000 }, // pages ask for the counts of others every 4 seconds
  workers: 1,
  use: {
    baseURL: process.env.BASE_URL ?? "http://127.0.0.1:8080",
    channel: process.env.CI ? "chrome" : undefined, // the runner brings its own
    locale: "de-CH",
    trace: "retain-on-failure",
  },
});
