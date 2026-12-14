import { type APIRequestContext, expect, test } from "@playwright/test";

type Version = { version: string; channel: string };

async function panelVersion(request: APIRequestContext): Promise<Version> {
  const response = await request.get("/api/v1/version");
  expect(response.ok()).toBeTruthy();
  return (await response.json()) as Version;
}

// The paths the panel's API has, from its OpenAPI document.
async function panelPaths(request: APIRequestContext): Promise<string[]> {
  const response = await request.get("/api/v1/openapi.json");
  expect(response.ok()).toBeTruthy();
  return Object.keys(((await response.json()) as { paths: Record<string, unknown> }).paths);
}

test.describe("the panel", () => {
  test("serves the web UI with its security headers", async ({ page }) => {
    const response = await page.goto("/");
    expect(response?.status()).toBe(200);
    await expect(page).toHaveTitle(/Racksail/);
    const headers = response?.headers() ?? {};
    expect(headers["content-security-policy"]).toContain("default-src 'self'");
    expect(headers["content-security-policy"]).toContain("frame-ancestors 'none'");
    expect(headers["x-content-type-options"]).toBe("nosniff");
  });

  test("was built with the web UI", async ({ page }) => {
    await page.goto("/");
    await expect(
      page.getByText("This binary was built without the web UI"),
      "the binary under test has no UI; run make ui before make e2e-local",
    ).toHaveCount(0);
  });

  test("loads nothing from other origins", async ({ page, baseURL }) => {
    const origin = new URL(baseURL ?? "").origin;
    const elsewhere: string[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (url.protocol !== "data:" && url.protocol !== "blob:" && url.origin !== origin) {
        elsewhere.push(request.url());
      }
    });
    await page.goto("/");
    await page.waitForLoadState("networkidle");
    expect(elsewhere).toEqual([]);
  });

  test("starts without errors", async ({ page, request }) => {
    // The UI reads the session first and runs without one when the panel
    // answers 404, as a panel whose API has no session yet does, or 401, as
    // an installed server's does before anyone signs in. The browser logs
    // either answer as an error all the same, so the 404 only counts once
    // the API has the session, and the 401 only from racksail dev, which
    // signs everyone in.
    const sessions = (await panelPaths(request)).includes("/api/v1/session");
    const withoutSession = (status: string) =>
      (status === "404" && !sessions) || (status === "401" && !process.env.RACKSAIL_E2E_DEV);
    const errors: string[] = [];
    page.on("pageerror", (error) => errors.push(error.message));
    page.on("console", (message) => {
      if (message.type() !== "error") {
        return;
      }
      const from = message.location().url;
      const status = /status of (\d{3})/.exec(message.text())?.[1];
      if (from && new URL(from).pathname === "/api/v1/session" && status && withoutSession(status)) {
        return;
      }
      errors.push(message.text());
    });
    await page.goto("/");
    await page.waitForLoadState("networkidle");
    expect(errors).toEqual([]);
  });

  test("reports its health and version", async ({ request }) => {
    const health = await request.get("/api/v1/health");
    expect(health.status()).toBe(200);
    expect(await health.json()).toMatchObject({ status: "ok" });
    const version = await panelVersion(request);
    expect(["stable", "beta", "nightly", "dev"]).toContain(version.channel);
    const expected = process.env.RACKSAIL_E2E_VERSION;
    if (expected) {
      expect(version.version).toBe(expected.replace(/^v/, ""));
    }
  });
});

test.describe("the shell", () => {
  // A build without a release version reports the dev channel wherever it
  // runs, so only RACKSAIL_E2E_DEV says the panel is racksail dev.
  test.skip(!process.env.RACKSAIL_E2E_DEV, "the shell needs a signed-in session, and only racksail dev signs everyone in");

  test("has its landmarks", async ({ page }, info) => {
    await page.goto("/");
    await expect(page.getByRole("main")).toBeVisible();
    await expect(page.getByRole("banner")).toBeVisible();
    // A phone keeps the navigation in a sheet that the top bar's menu
    // opens, and the skip link to the navigation leads to that menu.
    if (info.project.name === "phone") {
      const menu = page.getByRole("banner").getByRole("button", { name: "Open the menu" });
      await expect(menu).toHaveAttribute("aria-expanded", "false");
      await menu.click();
    }
    await expect(page.getByRole("navigation", { name: "Main" })).toBeVisible();
  });

  test("skips to the content from the keyboard", async ({ page }) => {
    await page.goto("/");
    await expect(page.getByRole("main")).toBeVisible();
    await page.keyboard.press("Tab");
    await expect(page.getByRole("link", { name: "Skip to content" })).toBeFocused();
    await page.keyboard.press("Enter");
    await expect(page.getByRole("main")).toBeFocused();
  });

  test("shows a page for addresses that don't exist", async ({ page }) => {
    await page.goto("/no-such-page");
    const main = page.getByRole("main");
    await expect(main.getByRole("heading", { level: 1 })).toBeVisible();
    await main.getByRole("link", { name: /home/i }).click();
    await expect(page).toHaveURL(/\/$/);
  });
});
