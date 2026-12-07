import { expect, type Page, test } from "@playwright/test";
import { waitForQuota } from "../quota";
import { screens } from "../screens";
import { intlWords, readPage, untranslated } from "./sweep";

// Every screen of a panel built with the pseudo-locales in pseudo.mjs, shown
// in each of them on a desktop and on a phone. In en-XA every message is
// bracketed and its letters accented, so unaccented words outside brackets
// are the server's data, the browser's own words for units, dates and
// lists, or text that skipped the catalogs, as sweep.ts tells apart; text
// there is a third longer than in English, and must neither push the page
// sideways nor get cut off. In ar-XB the panel lays itself out right to
// left, and every part of the page must sit where it sits left to right,
// mirrored.

/** Records every string and number the API sends, which the panel shows as it is. */
function recordData(page: Page): Set<string> {
  const data = new Set<string>();
  const collect = (value: unknown): void => {
    if (typeof value === "string" || typeof value === "number") {
      data.add(String(value));
    } else if (Array.isArray(value)) {
      value.forEach(collect);
    } else if (value && typeof value === "object") {
      Object.values(value).forEach(collect);
    }
  };
  page.on("response", async (response) => {
    const json = (response.headers()["content-type"] ?? "").includes("json");
    if (json && new URL(response.url()).pathname.startsWith("/api/")) {
      // A navigation can discard the body of a response it interrupted.
      collect(await response.json().catch(() => null));
    }
  });
  return data;
}

async function show(page: Page, path: string): Promise<void> {
  await page.goto(path);
  await page.waitForLoadState("networkidle");
  await page.evaluate(() => document.fonts.ready);
  await expect(page.getByRole("main")).toBeVisible();
}

/** Text and labels on the page that no catalog wrote. */
async function untranslatedText(page: Page, data: Set<string>): Promise<string[]> {
  const reading = await page.evaluate(readPage);
  // The panel names regions whose codes the data holds in the browser's words.
  const regions = [...data].filter((d) => /^[A-Z]{2}$/.test(d));
  const words = await page.evaluate(intlWords, [reading.locale, regions] as [string, string[]]);
  return untranslated(reading, [...data], words);
}

/** A page wider than the window, and text cut off without an ellipsis. */
async function overflow(page: Page): Promise<string[]> {
  return page.evaluate(() => {
    const problems: string[] = [];
    const root = document.documentElement;
    if (root.scrollWidth > window.innerWidth + 1) {
      problems.push(`the page is ${root.scrollWidth}px wide in a ${window.innerWidth}px window, so it scrolls sideways`);
    }
    const describe = (el: Element) => `<${el.tagName.toLowerCase()}> "${(el.textContent ?? "").trim().slice(0, 60)}"`;
    for (const el of document.body.querySelectorAll<HTMLElement>("*")) {
      const style = getComputedStyle(el);
      const clips = style.overflowX === "hidden" || style.overflowX === "clip";
      // Visually hidden text, such as a skip link, is clipped on purpose.
      if (!clips || style.textOverflow === "ellipsis" || el.clientWidth <= 1 || !el.checkVisibility()) {
        continue;
      }
      const hasText = [...el.childNodes].some((n) => n.nodeType === Node.TEXT_NODE && (n.textContent ?? "").trim() !== "");
      if (hasText && el.scrollWidth > el.clientWidth + 1) {
        problems.push(`${describe(el)} is cut off: its text needs ${el.scrollWidth}px and gets ${el.clientWidth}px`);
      }
    }
    return problems;
  });
}

type Box = { name: string; x: number; width: number };

/** Where the page's landmarks sit across the window. */
async function landmarks(page: Page): Promise<Box[]> {
  return page.evaluate(() => {
    const selector = "header, nav, main, aside, footer, [role=banner], [role=navigation], [role=main], [role=complementary], [role=contentinfo]";
    return [...document.querySelectorAll<HTMLElement>(selector)]
      .filter((el) => el.checkVisibility() && el.getBoundingClientRect().width > 0)
      .map((el, i) => {
        const r = el.getBoundingClientRect();
        // Without the direction marks ar-XB puts in labels, for the report.
        const label = (el.getAttribute("aria-label") ?? el.getAttribute("role") ?? "").replace(/[\u200e\u200f\u202a-\u202e]/g, "");
        return { name: `${i + 1}. <${el.tagName.toLowerCase()}> ${label}`.trim(), x: r.x, width: r.width };
      });
  });
}

/**
 * Lays the page out left to right, or back as it was. Radix's parts carry
 * the direction the panel gives them on their own elements, and so may
 * others, so every element that says right to left turns, not the
 * document alone, or what they hold would stay right to left.
 */
async function turn(page: Page, leftToRight: boolean): Promise<void> {
  await page.evaluate((leftToRight) => {
    const turned = "data-pseudo-turned";
    if (leftToRight) {
      for (const el of document.querySelectorAll('[dir="rtl"]')) {
        el.setAttribute(turned, "");
        el.setAttribute("dir", "ltr");
      }
      return;
    }
    for (const el of document.querySelectorAll(`[${turned}]`)) {
      el.removeAttribute(turned);
      el.setAttribute("dir", "rtl");
    }
  }, leftToRight);
}

test("every screen reads and fits in the pseudo-locale", async ({ page }, testInfo) => {
  const locale = testInfo.project.use.locale ?? "";
  const rightToLeft = locale.startsWith("ar");
  const data = recordData(page);
  const all = await screens(page);
  // Each screen loads, is photographed and read in turn, on a phone as on a desktop.
  test.setTimeout(30_000 + all.length * 5_000);
  for (const { path, name } of all) {
    await test.step(name, async () => {
      await waitForQuota(page.request);
      await show(page, path);
      const root = page.locator("html");
      await expect(root).toHaveAttribute("lang", locale);
      await expect(root).toHaveAttribute("dir", rightToLeft ? "rtl" : "ltr");
      await testInfo.attach(`${name} in ${locale}`, { body: await page.screenshot({ fullPage: true }), contentType: "image/png" });

      expect.soft(await overflow(page), `${name} doesn't fit`).toEqual([]);
      if (!rightToLeft) {
        expect.soft(await untranslatedText(page, data), `${name} shows text that isn't from a message catalog`).toEqual([]);
        return;
      }

      // The same page laid out left to right must be the mirror image.
      const width = await page.evaluate(() => document.documentElement.clientWidth);
      const rtl = await landmarks(page);
      await turn(page, true);
      const ltr = await landmarks(page);
      await turn(page, false);
      expect(rtl.map((b) => b.name), `${name} has other landmarks right to left`).toEqual(ltr.map((b) => b.name));
      const unmirrored = rtl.flatMap((box, i) => {
        const other = ltr[i];
        if (!other) {
          return [];
        }
        const mirrored = width - other.x - other.width;
        return Math.abs(box.x - mirrored) > 2 || Math.abs(box.width - other.width) > 2
          ? [`${box.name} spans ${Math.round(box.x)}px to ${Math.round(box.x + box.width)}px right to left, not ${Math.round(mirrored)}px to ${Math.round(mirrored + other.width)}px`]
          : [];
      });
      expect.soft(unmirrored, `${name} doesn't mirror right to left`).toEqual([]);
    });
  }
});
