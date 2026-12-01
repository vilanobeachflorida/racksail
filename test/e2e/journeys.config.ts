import { fileURLToPath } from "node:url";
import { defineConfig, devices } from "@playwright/test";
import { hiddenBelow } from "./hidden";

// The journeys: what people do with the panel from start to finish, each
// against a racksail dev of its own that starts afresh for it
// (journeys/panel.ts). They run the binary make e2e-journeys builds, with
// the UI, on 127.0.0.1:7370 and the ports after it, one per worker.
//
//   npx playwright test --config journeys.config.ts
const journeys = fileURLToPath(new URL("./journeys", import.meta.url));

export default defineConfig({
  testDir: journeys,
  // The catalog the journeys install from, published once for the run.
  globalSetup: "./journeys/global-setup.ts",
  testMatch: "*.spec.ts",
  testIgnore: hiddenBelow(journeys),
  fullyParallel: true,
  // Every worker runs a whole panel, whose simulated server takes as long
  // as a small real one to install and start what a journey needs.
  workers: Number(process.env.RACKSAIL_E2E_JOURNEY_WORKERS ?? 2),
  forbidOnly: Boolean(process.env.CI),
  retries: process.env.CI ? 1 : 0,
  timeout: 6 * 60_000,
  expect: { timeout: 15_000 },
  reporter: [["list"], ["html", { open: "never", outputFolder: process.env.RACKSAIL_E2E_REPORT ?? "playwright-report" }]],
  outputDir: process.env.RACKSAIL_E2E_RESULTS ?? "test-results",
  use: {
    trace: "retain-on-failure",
    screenshot: "only-on-failure",
  },
  projects: [{ name: "journeys", use: { ...devices["Desktop Chrome"] } }],
});
