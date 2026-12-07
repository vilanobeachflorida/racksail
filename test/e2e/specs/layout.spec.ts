import { expect, type Page, test } from "@playwright/test";
import { waitForQuota } from "../quota";
import { type Screen, screens } from "../screens";

// The shell fills the window and only its content area scrolls. Content that
// escaped it, such as absolutely positioned text for screen readers placed
// against the page rather than the scroller, would make the page itself
// taller than the window, so the wheel, the End key or scrolling over the
// rail would move the whole shell away and leave a blank page. An installed
// server shows the suites the page that makes its first admin or signs
// people in instead, which may scroll as any page does.
test.skip(!process.env.RACKSAIL_E2E_DEV, "the shell needs a signed-in session, and only racksail dev signs everyone in");

/** How far the page reaches past the window, down and across. */
async function overflow(page: Page): Promise<{ down: number; across: number }> {
  return page.evaluate(() => {
    const doc = document.scrollingElement ?? document.documentElement;
    return { down: doc.scrollHeight - window.innerHeight, across: doc.scrollWidth - window.innerWidth };
  });
}

// The settings that list every module are the longest screen a fresh panel
// has, with a label for screen readers in each module's card.
const long: Screen[] = [{ path: "/settings/modules", name: "/settings/modules" }];

test("no screen makes the page outgrow the window", async ({ page }) => {
  const all = [...(await screens(page)), ...long];
  test.setTimeout(30_000 + all.length * 5_000);
  for (const screen of all) {
    await test.step(screen.name, async () => {
      await waitForQuota(page.request);
      await page.goto(screen.path);
      await page.waitForLoadState("networkidle");
      const past = await overflow(page);
      expect.soft(past.down, `${screen.name} is taller than the window`).toBeLessThanOrEqual(0);
      expect.soft(past.across, `${screen.name} is wider than the window`).toBeLessThanOrEqual(0);
    });
  }
});

test("scrolling to the end of a long screen keeps the shell in place", async ({ page }) => {
  await page.goto(long[0]?.path ?? "/");
  await page.waitForLoadState("networkidle");
  const content = page.locator("#content");
  await content.hover();
  await page.mouse.wheel(0, 20_000);
  await page.keyboard.press("End");
  await expect.poll(() => page.evaluate(() => window.scrollY)).toBe(0);
  await expect(page.getByRole("banner")).toBeInViewport();
  expect(await content.evaluate((main) => main.scrollTop)).toBeGreaterThan(0);
});
