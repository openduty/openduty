import { defineConfig, devices } from "@playwright/test";

const port = process.env.E2E_PORT ?? "18900";
export const base = `http://127.0.0.1:${port}`;

export default defineConfig({
  testDir: "./e2e",
  timeout: 30_000,
  expect: { timeout: 7_000 },
  fullyParallel: true,
  workers: process.env.CI ? 2 : 4,
  retries: 0, // a flaky test is a bug to fix, not to hide
  forbidOnly: !!process.env.CI,
  reporter: process.env.CI ? [["list"], ["html", { open: "never" }]] : "list",
  use: { baseURL: base, trace: "retain-on-failure", screenshot: "only-on-failure", video: "retain-on-failure" },
  webServer: {
    command: "bash e2e/serve.sh",
    wait: { stdout: /E2E READY/ }, // printed once the server is up and the role members are seeded
    reuseExistingServer: !process.env.CI,
    timeout: 240_000,
    stdout: "pipe",
  },
  projects: [
    { name: "chromium", use: { ...devices["Desktop Chrome"] } },
    // register.spec.ts flips an installation-wide switch, so it runs in one browser only.
    { name: "firefox", use: { ...devices["Desktop Firefox"] }, testIgnore: /register\.spec\.ts/ },
    { name: "webkit", use: { ...devices["Desktop Safari"] }, testIgnore: /register\.spec\.ts/ },
    { name: "phone", use: { ...devices["Pixel 7"] }, testMatch: /phone\.spec\.ts/ },
  ],
});
