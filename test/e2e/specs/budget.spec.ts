import { gzipSync } from "node:zlib";
import { type APIRequestContext, expect, type Page, test } from "@playwright/test";

// The first screen, the shell and what the home screen loads with it, stays
// under 250 KB compressed (docs/architecture/conventions.md), and so does
// the page that signs people in, as npm run build checks before the panel
// embeds them; module screens load lazily on top of it. Sizes are gzip at its
// highest level, whatever the server sends.
const budget = 250_000;

const kb = (bytes: number) => `${(bytes / 1000).toFixed(1)} KB`;

type ModuleInfo = { state?: string; manifest?: { id?: string; required?: boolean } };

/**
 * The modules on that a fresh panel keeps off. The budget is a fresh
 * panel's (docs/architecture/internals.md), whose home screen shows only
 * the cards of the modules that are always on; any other module on adds
 * its rest and card. A panel that won't say, as an installed server
 * before anyone signs in, shows the sign-in screen, which loads none.
 */
async function optionalModulesOn(request: APIRequestContext): Promise<string[]> {
  const answer = await request.get("/api/v1/modules");
  if (!answer.ok()) {
    return [];
  }
  const { modules } = (await answer.json()) as { modules: ModuleInfo[] | null };
  return (modules ?? [])
    .filter((m) => !m.manifest?.required && m.state !== undefined && m.state !== "off")
    .map((m) => m.manifest?.id ?? "");
}

/** Opens a panel and holds all the code and styles that loads to the budget. */
async function expectWithinBudget(page: Page, panel: string, what: string) {
  const { origin } = new URL(panel);
  const loads: Promise<[string, number]>[] = [];
  page.on("response", (response) => {
    const type = response.request().resourceType();
    const url = new URL(response.url());
    if ((type === "script" || type === "stylesheet") && url.origin === origin && response.status() === 200) {
      loads.push(response.body().then((body) => [url.pathname, gzipSync(body, { level: 9 }).length]));
    }
  });
  await page.goto(`${origin}/`);
  await page.waitForLoadState("networkidle");
  const sizes = await Promise.all(loads);
  expect(sizes.length, `${what} loaded no code`).toBeGreaterThan(0);
  const total = sizes.reduce((sum, [, size]) => sum + size, 0);
  const report = sizes.map(([path, size]) => `${path}: ${kb(size)}`).join("\n");
  expect(total, `${what} loads ${kb(total)} compressed:\n${report}`).toBeLessThanOrEqual(budget);
}

test.beforeEach(({}, info) => {
  test.skip(info.project.name !== "desktop", "the bundle is the same on every device");
});

test("the first screen loads within the bundle budget", async ({ page, request, baseURL }) => {
  const on = await optionalModulesOn(request);
  test.skip(on.length > 0, `the budget is a fresh panel's, and this one has ${on.join(", ")} on`);
  await expectWithinBudget(page, baseURL ?? "", "the first screen");
});

// On an installed server the first screen is the sign-in page, which the test
// above measures there. racksail dev signs everyone in, so here it's measured
// on the panel of the sign-in suite.
test("the sign-in page loads within the bundle budget", async ({ page }) => {
  const panel = process.env.RACKSAIL_E2E_SIGNIN_URL;
  test.skip(!panel, "needs racksail dev --sign-in, which test/e2e/local.sh starts");
  await expectWithinBudget(page, panel ?? "", "the sign-in page");
});
