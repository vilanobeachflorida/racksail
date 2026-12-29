import { expect, type Page, test } from "@playwright/test";
import { waitForQuota } from "../quota";
import { type Screen, screens } from "../screens";

// The shell fills the window and only its content area scrolls. Content that
// escaped it, such as absolutely positioned text for screen readers placed
// against the page rather than the scroller, would make the page itself
// taller than the window, so the wheel, the End key or scrolling over the
// sidebar would move the whole shell away and leave a blank page. An installed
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

// The sidebar is wide enough for each word of its labels, which wrap only
// between words; a word broken across lines would read as two.
test("the sidebar keeps each word of its labels on one line", async ({ page }, info) => {
  test.skip(info.project.name !== "desktop", "the sidebar shows on wide screens");
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.goto("/");
  await page.waitForLoadState("networkidle");
  await page.evaluate(() => document.fonts.ready);
  // The pages of every row too, which have less room.
  const folded = page.locator("#navigation").getByRole("button", { name: /^Pages of /, expanded: false });
  while ((await folded.count()) > 0) {
    await folded.first().click();
  }
  const broken = await page.locator("#navigation").evaluate((nav) => {
    const found: string[] = [];
    for (const label of nav.querySelectorAll("a > span")) {
      const text = label.firstChild;
      if (!(text instanceof Text)) {
        continue;
      }
      // A label may break after a hyphen it has, as in Wake-on-LAN.
      for (const word of text.data.matchAll(/[^\s-]+-?/g)) {
        const range = document.createRange();
        range.setStart(text, word.index);
        range.setEnd(text, word.index + word[0].length);
        const lines = new Set([...range.getClientRects()].map((rect) => Math.round(rect.top)));
        if (lines.size > 1) {
          found.push(`${text.data}: ${word[0]}`);
        }
      }
    }
    return found;
  });
  expect(broken).toEqual([]);
});

// A phone's top bar has no room beside its buttons for the page's name, so
// the name takes a row of its own under them rather than being cut short.
test("the top bar shows a phone the page's whole name", async ({ page }, info) => {
  test.skip(info.project.name !== "phone", "phones have the least room");
  for (const width of [412, 375]) {
    await page.setViewportSize({ width, height: 800 });
    for (const path of ["/settings", "/settings/appearance"]) {
      await page.goto(path);
      await page.waitForLoadState("networkidle");
      const name = page.getByRole("banner").locator("li:last-child > [aria-current='page']");
      await expect(name).toBeVisible();
      const shown = await name.evaluate((element) => ({
        cut: element.scrollWidth > element.clientWidth,
        width: element.getBoundingClientRect().width,
      }));
      expect.soft(shown.cut, `${path} at ${width} pixels cuts the name short`).toBe(false);
      expect.soft(shown.width, `${path} at ${width} pixels`).toBeGreaterThan(40);
    }
  }
});
