import { readFileSync } from "node:fs";
import path from "node:path";
import type { APIRequestContext, Page } from "@playwright/test";
import { zip } from "./catalog";
import { applyPreview } from "./flows";
import { expect, repo, test } from "./panel";

// How the panel looks and works for someone: light or dark, contrast,
// density, text size and motion, the clock, which follow them to every
// browser, and the server's theme, which everyone sees.

const html = (page: Page) => page.locator("html");

/** The preferences the person's account keeps, which every browser they sign in on gets. */
async function kept(request: APIRequestContext): Promise<Record<string, unknown>> {
  const session = await (await request.get("/api/v1/session")).json();
  return session.preferences ?? {};
}

test("keeps a person's appearance and preferences in every browser", async ({ page, browser, panel }) => {
  await page.goto("/settings/appearance");
  await expect(page.getByRole("heading", { level: 1, name: "Appearance" })).toBeVisible();

  await test.step("appearance", async () => {
    await page.getByRole("radiogroup", { name: "Light or dark" }).getByRole("radio", { name: "Dark" }).check();
    await expect(html(page)).toHaveAttribute("data-theme", "dark");
    await page.getByRole("radiogroup", { name: "Contrast" }).getByRole("radio", { name: "High" }).check();
    await expect(html(page)).toHaveAttribute("data-contrast", "high");
    await page.getByRole("radiogroup", { name: "Density" }).getByRole("radio", { name: "Compact" }).check();
    await expect(html(page)).toHaveAttribute("data-density", "compact");
    await page.getByRole("radiogroup", { name: "Text size" }).getByRole("radio", { name: "Large", exact: true }).check();
    await expect(html(page)).toHaveAttribute("data-text-size", "large");
    await page.getByRole("radiogroup", { name: "Motion" }).getByRole("radio", { name: "Reduce motion" }).check();
    await expect(html(page)).toHaveAttribute("data-motion", "reduce");
    // The account keeps each change, one after the other, in the background.
    await expect
      .poll(() => kept(page.request))
      .toMatchObject({ mode: "dark", contrast: "high", density: "compact", textSize: "large", motion: "reduce" });
  });

  await test.step("preferences", async () => {
    await page.goto("/settings/general");
    await page.getByRole("radiogroup", { name: "Clock" }).getByRole("radio", { name: /^24-hour/ }).check();
    await page.getByRole("switch", { name: "Use single-key shortcuts" }).click();
    await expect(page.getByRole("switch", { name: "Use single-key shortcuts" })).not.toBeChecked();
    await expect.poll(() => kept(page.request)).toMatchObject({ hourCycle: "h23", letterShortcuts: false, motion: "reduce" });
  });

  await test.step("in another browser", async () => {
    // A browser with nothing of its own saved gets them from the account.
    const other = await browser.newContext({ baseURL: panel.url });
    try {
      const elsewhere = await other.newPage();
      await elsewhere.goto("/settings/general");
      await expect(html(elsewhere)).toHaveAttribute("data-theme", "dark");
      await expect(html(elsewhere)).toHaveAttribute("data-contrast", "high");
      await expect(html(elsewhere)).toHaveAttribute("data-density", "compact");
      await expect(html(elsewhere)).toHaveAttribute("data-text-size", "large");
      await expect(html(elsewhere)).toHaveAttribute("data-motion", "reduce");
      await expect(elsewhere.getByRole("radio", { name: /^24-hour/ })).toBeChecked();
      await expect(elsewhere.getByRole("switch", { name: "Use single-key shortcuts" })).not.toBeChecked();
    } finally {
      await other.close();
    }
  });

  await test.step("back to the system's", async () => {
    await page.goto("/settings/appearance");
    await page.getByRole("radiogroup", { name: "Light or dark" }).getByRole("radio", { name: "Match the system" }).check();
    await expect(html(page)).not.toHaveAttribute("data-theme", /.+/);
  });
});

test("gives the server a theme of its own, and goes back to Racksail's", async ({ page }) => {
  // The Compact theme from the official catalog, packaged as anyone
  // packages a theme: its theme.yaml in a zip.
  const theme = readFileSync(path.join(repo, "catalog", "themes", "compact", "theme.yaml"), "utf8");
  await page.goto("/settings/appearance");
  const server = page.getByRole("region", { name: "The server's theme" });
  await expect(server.getByText("Racksail's own theme, for now.")).toBeVisible();
  const chooser = page.waitForEvent("filechooser");
  await server.getByRole("button", { name: "Upload a theme package" }).click();
  await (await chooser).setFiles({ name: "compact.zip", mimeType: "application/zip", buffer: zip({ "theme.yaml": theme }) });
  const previewed = await page
    .getByRole("dialog")
    .filter({ has: page.getByRole("button", { name: "Apply", exact: true }) })
    .waitFor({ timeout: 5_000 })
    .then(() => true)
    .catch(() => false);
  if (previewed) {
    await applyPreview(page);
  }
  await expect(server.getByText(/Now: Compact 1\.0\.0/)).toBeVisible({ timeout: 30_000 });
  await expect(page.getByRole("list", { name: "Theme layers, from the bottom" })).toContainText("The server's theme: Compact");
  // Everyone gets it, a new browser included.
  await page.reload();
  await expect(page.getByRole("list", { name: "Theme layers, from the bottom" })).toContainText("The server's theme: Compact");

  await server.getByRole("button", { name: "Go back to Racksail's theme" }).click();
  const confirm = page.getByRole("alertdialog");
  if (await confirm.isVisible().catch(() => false)) {
    await confirm.getByRole("button").last().click();
  }
  const reset = await page
    .getByRole("dialog")
    .filter({ has: page.getByRole("button", { name: "Apply", exact: true }) })
    .waitFor({ timeout: 5_000 })
    .then(() => true)
    .catch(() => false);
  if (reset) {
    await applyPreview(page);
  }
  await expect(server.getByText("Racksail's own theme, for now.")).toBeVisible({ timeout: 30_000 });
});
