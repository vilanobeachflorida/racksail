import type { Page } from "@playwright/test";
import { page as served, visit } from "./edge";
import { accountZone, applyPreview, openAccount, turnOn } from "./flows";
import { expect, type Panel, test } from "./panel";

// Sites: one from a Git repository, with its domain's DNS records made and
// its certificate obtained on their own, deployed, deployed again from
// another branch, rolled back, copied to staging and pushed back; and one
// from the catalog. Each step is checked where visitors see it, through
// the edge, over HTTPS with a certificate for the site's name.

// racksail dev's demo repository, which has a main and a next branch.
const repository = "https://git.example.com/demo/site.git";
const mainPage = "from the main branch";
const nextPage = "from the next branch";

async function account(page: Page): Promise<void> {
  await turnOn(page.request, "web", "dns");
  const id = await openAccount(page.request, "acme", "Acme");
  await accountZone(page.request, id, "example.com");
}

/** Deploys the site on screen, from a ref of its repository or its production branch. */
async function deploy(page: Page, ref?: string): Promise<void> {
  await page.getByRole("button", { name: "Deploy", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "Deploy" });
  if (ref) {
    await dialog.getByRole("textbox", { name: "Branch, tag or commit" }).fill(ref);
  }
  await dialog.getByRole("button", { name: "Preview the change" }).click();
  await applyPreview(page);
}

/** The release the site on screen runs, as its overview says. */
async function liveRelease(page: Page): Promise<string> {
  await page.getByRole("tab", { name: "Overview" }).click();
  const term = page.getByRole("term").filter({ hasText: /^Live release$/ });
  return (await term.locator("xpath=following-sibling::dd[1]").innerText()).trim();
}

async function serves(panel: Panel, host: string, text: string): Promise<void> {
  await expect.poll(() => served(panel, host), { timeout: 60_000, message: `${host} serves "${text}"` }).toContain(text);
}

test("creates a site from Git with its DNS and certificate, deploys, rolls back, stages and pushes", async ({ page, panel }) => {
  test.setTimeout(8 * 60_000);
  await account(page);

  await test.step("from a Git repository, with automatic DNS", async () => {
    await page.goto("/web/sites/new");
    await page.getByRole("button", { name: /^A Git repository/ }).click();
    await page.getByRole("button", { name: "Continue" }).click();
    await page.getByRole("textbox", { name: "Domain" }).fill("demo.example.com");
    await page.getByRole("textbox", { name: "Short name" }).fill("demo");
    await page.getByRole("textbox", { name: "Repository" }).fill(repository);
    await page.getByRole("textbox", { name: "Branch" }).fill("main");
    await page.getByRole("button", { name: "Preview the change" }).click();
    // The zone is this server's, so the site's records come with it, which
    // the preview names by their kind's title.
    const preview = page.getByRole("dialog", { name: "Preview the change" });
    await expect(preview).toContainText("DNS record");
    await applyPreview(page);
    await expect(page.getByRole("heading", { level: 1, name: "demo" })).toBeVisible({ timeout: 60_000 });

    await page.getByRole("tab", { name: "Domains" }).click();
    await expect(page.getByText("Verified through this server's DNS")).toBeVisible({ timeout: 60_000 });
    await page.getByRole("button", { name: "Look them up" }).click();
    await expect(page.getByRole("row", { name: /demo\.example\.com A 203\.0\.113\.10 Kept here/ })).toBeVisible();
    await expect(page.getByRole("row", { name: /demo\.example\.com AAAA 2001:db8::10 Kept here/ })).toBeVisible();
  });

  await test.step("deploy, with a certificate for the domain", async () => {
    await deploy(page);
    await expect.poll(() => liveRelease(page), { timeout: 120_000 }).toBe("r1");
    await serves(panel, "demo.example.com", mainPage);
    const answer = await visit(panel, "demo.example.com");
    expect(answer.status).toBe(200);
    expect(answer.names).toContain("demo.example.com");
    expect(answer.issuer).toContain("Racksail Local CA");
  });

  await test.step("deploy another branch", async () => {
    await deploy(page, "next");
    await expect.poll(() => liveRelease(page), { timeout: 120_000 }).toBe("r2");
    await serves(panel, "demo.example.com", nextPage);
  });

  await test.step("roll back", async () => {
    await page.getByRole("tab", { name: "Deploys" }).click();
    const releases = page.getByRole("tabpanel", { name: "Deploys" }).getByRole("listitem");
    await expect(releases.filter({ hasText: "r2" }).filter({ hasText: "Live" })).toBeVisible();
    await releases.filter({ hasText: /^r1/ }).getByRole("button", { name: "Go back to this" }).click();
    await applyPreview(page);
    await expect.poll(() => liveRelease(page), { timeout: 120_000 }).toBe("r1");
    await serves(panel, "demo.example.com", mainPage);
  });

  await test.step("stage and push", async () => {
    await page.getByRole("tab", { name: "Overview" }).click();
    await page.getByRole("button", { name: "Make a staging copy" }).click();
    await applyPreview(page, "Make a staging copy of demo");
    const copy = page.getByRole("link", { name: /^demo-staging / });
    await expect(copy).toBeVisible({ timeout: 120_000 });
    const address = ((await copy.innerText()).split(/\s+/)[1] ?? "").trim();
    expect(address).toMatch(/\.test$/);
    await copy.click();
    await expect(page.getByRole("heading", { level: 1, name: "demo-staging" })).toBeVisible();
    // Staging starts from production's files, and changes on its own.
    await serves(panel, address, mainPage);
    await deploy(page, "next");
    await serves(panel, address, nextPage);
    await serves(panel, "demo.example.com", mainPage);

    await page.getByRole("button", { name: "More actions" }).click();
    await page.getByRole("menuitem", { name: "Push to production" }).click();
    const push = page.getByRole("dialog", { name: "Push to production" });
    await push.getByRole("switch", { name: "Files" }).click();
    await push.getByRole("button", { name: "Preview the change" }).click();
    await applyPreview(page);
    await serves(panel, "demo.example.com", nextPage);
    // Production keeps what was pushed, as its overview says.
    await page.getByRole("link", { name: "Open the production site, demo" }).click();
    await expect(page.getByRole("heading", { level: 1, name: "demo" })).toBeVisible();
    await expect.poll(() => liveRelease(page), { timeout: 60_000 }).not.toBe("r1");
    await page.reload();
    await serves(panel, "demo.example.com", nextPage);
  });
});

test("installs a site from the catalog", async ({ page, panel, catalog }) => {
  await account(page);
  await page.goto(`/marketplace/items/${catalog.id}/static-site`);
  await expect(page.getByRole("heading", { level: 1, name: "Static site" })).toBeVisible();
  await page.getByRole("main").getByRole("link", { name: "Install", exact: true }).click();
  await page.getByRole("textbox", { name: /^Domain/ }).fill("starter.example.com");
  await page.getByRole("textbox", { name: "Site name" }).fill("starter");
  await page.getByRole("button", { name: "Continue" }).click();
  // With one account, it goes there.
  await expect(page.getByText("It goes into Acme.")).toBeVisible();
  await page.getByRole("button", { name: "Preview the change" }).click();
  await applyPreview(page, /Install Static site/);
  await expect(page).toHaveURL(/\/marketplace\/installed\/inst_/, { timeout: 60_000 });
  await expect(page.getByRole("heading", { level: 1, name: "Static site" })).toBeVisible();
  // The install's state comes first, its site's after it.
  await expect(page.getByText("Working", { exact: true })).toHaveCount(2, { timeout: 120_000 });
  await serves(panel, "starter.example.com", "Installed from the catalog.");
  const answer = await visit(panel, "starter.example.com");
  expect(answer.names).toContain("starter.example.com");

  // The site is the account's like any other.
  await page.getByRole("link", { name: "Site", exact: true }).click();
  await expect(page.getByRole("heading", { level: 1, name: "starter" })).toBeVisible();
});
