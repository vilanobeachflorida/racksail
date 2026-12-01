import type { APIRequestContext, Locator, Page } from "@playwright/test";
import { page as served } from "./edge";
import { accountZone, applyPreview, make, openAccount, turnOn } from "./flows";
import { expect, type Panel, test } from "./panel";

// Backups: the backup key, a destination on this server's own disk, and a
// daily policy that takes the server and every account, run by hand once
// it is scheduled. A page of a site then comes back from the backup, as
// visitors see, and a database is loaded back from its dump. The site and
// the database are made through the API, as their own journeys make them
// in the panel.

// racksail dev's demo repository, whose main branch has one page.
const repository = "https://git.example.com/demo/site.git";
const mainPage = "from the main branch";

/** The release a site serves, as an answer of the API says. */
async function release(request: APIRequestContext, site: string): Promise<string> {
  const answer = await request.get(`/api/v1/web/sites/${site}`);
  return answer.ok() ? (((await answer.json()) as { status?: { release?: string } }).status?.release ?? "") : "";
}

/** An account with a site deployed from Git, and a database, for backups to take. */
async function account(request: APIRequestContext): Promise<void> {
  await turnOn(request, "web", "dns", "databases", "files", "backups");
  const id = await openAccount(request, "acme", "Acme");
  await accountZone(request, id, "example.com");
  const scope = { level: "account", id };
  const site = await make(
    request,
    "/api/v1/web/sites",
    "web.site",
    {
      scope,
      spec: {
        name: "shop",
        domains: [{ name: "shop.example.com" }],
        stack: "static",
        source: { type: "git", git: { url: repository, branch: "main" } },
      },
    },
    "degraded",
  );
  const deploy = await request.post(`/api/v1/web/sites/${site}/actions/deploy`, { data: {} });
  expect(deploy.ok(), await deploy.text()).toBe(true);
  await expect.poll(() => release(request, site), { timeout: 120_000, message: "the site is deployed" }).toBe("r1");
  const server = await make(request, "/api/v1/databases/servers", "databases.server", {
    scope: { level: "server" },
    spec: { name: "main", engine: "mariadb" },
  });
  await make(request, "/api/v1/databases/databases", "databases.database", { scope, spec: { name: "acme_shop", server } });
}

async function serves(panel: Panel, host: string, text: string | RegExp): Promise<void> {
  await expect.poll(() => served(panel, host), { timeout: 60_000, message: `${host} serves ${text}` }).toMatch(text);
}

/** What a term of the screen's facts says. */
function fact(page: Page, term: string): Locator {
  return page.getByRole("main").getByRole("term").filter({ hasText: new RegExp(`^${term}$`) }).locator("xpath=following-sibling::dd[1]");
}

/** The newest restore on the restores screen, once it is done. */
async function restored(page: Page, what: string): Promise<Locator> {
  await expect(page).toHaveURL(/\/backups\/restores$/);
  const row = page.getByRole("table", { name: "Restores" }).getByRole("row").filter({ hasText: what }).first();
  await expect(row).toContainText("Done", { timeout: 120_000 });
  return row;
}

test("schedules a backup, runs it, and restores a file and a database from it", async ({ page, panel }) => {
  test.setTimeout(8 * 60_000);
  await account(page.request);
  let fingerprint = "";

  await test.step("the backup key", async () => {
    await page.goto("/backups/key");
    await page.getByRole("button", { name: "Make the backup key" }).click();
    const shown = page.getByRole("paragraph").filter({ hasText: /^Backup key/ });
    await expect(shown).toBeVisible();
    const groups = await shown.locator("span:not(.sr-only)").allInnerTexts();
    expect(groups.join("").length).toBeGreaterThan(20);
    await page.getByRole("checkbox", { name: "I saved the key somewhere safe, away from this server" }).check();
    await page.getByRole("button", { name: "I've saved it" }).click();
    // Spaces and case don't matter when it's typed back.
    await page.getByRole("textbox", { name: "Backup key" }).fill(groups.join(" ").toLowerCase());
    await page.getByRole("button", { name: "Keep this key" }).click();
    await applyPreview(page, /^Keep the backup key /);
    await expect(fact(page, "Fingerprint")).toHaveText(/^\w{4}-\w{4}$/, { timeout: 60_000 });
    fingerprint = (await fact(page, "Fingerprint").innerText()).trim();
  });

  await test.step("a destination on this server's disk", async () => {
    await page.goto("/backups/destinations/new");
    await page.getByRole("textbox", { name: "Name" }).fill("local-disk");
    await expect(page.getByRole("radio", { name: /^This server/ })).toBeChecked();
    await page.getByRole("button", { name: "Preview the change" }).click();
    await applyPreview(page, "Add the destination local-disk");
    await expect(page.getByRole("heading", { level: 1, name: "local-disk" })).toBeVisible({ timeout: 60_000 });
    await expect(page.getByText("Ready", { exact: true })).toBeVisible({ timeout: 120_000 });
    await expect(fact(page, "Where")).toHaveText("/srv/racksail/backups/local-disk");
    await expect(fact(page, "Opens with key")).toHaveText(fingerprint);
  });

  await test.step("a daily policy, run by hand", async () => {
    await page.goto("/backups/policies/new");
    await page.getByRole("textbox", { name: "Name" }).fill("nightly");
    await page.getByRole("checkbox", { name: /^the server itself/ }).check();
    await expect(page.getByRole("radio", { name: "Every account, those opened later too" })).toBeChecked();
    await expect(page.getByRole("radio", { name: "Every day" })).toBeChecked();
    await page.getByRole("checkbox", { name: /^local-disk/ }).check();
    await page.getByRole("button", { name: "Preview the change" }).click();
    await applyPreview(page, "Add the policy nightly");
    await expect(page.getByRole("heading", { level: 1, name: "nightly" })).toBeVisible({ timeout: 60_000 });
    await expect(fact(page, "How often")).toHaveText("Every day");
    await expect(fact(page, "Where")).toHaveText("local-disk");
    // Scheduled: the next backup has its time within the backup window.
    await expect(fact(page, "Next")).toHaveText(/\d{4}/);

    await page.getByRole("button", { name: "Back up now" }).click();
    await applyPreview(page, "Back up nightly now");
    const job = page.getByRole("dialog", { name: "Back up nightly now" });
    await expect(job.getByText("Done", { exact: true })).toBeVisible({ timeout: 60_000 });
    await job.getByRole("button", { name: "Close" }).first().click();
    const ran = page.getByRole("table", { name: "Backups that ran" }).getByRole("row").filter({ hasText: "started by hand" });
    await expect(async () => {
      await page.reload();
      await expect(ran.getByRole("cell").nth(1)).toHaveText(/^Worked/, { timeout: 2_000 });
    }).toPass({ timeout: 120_000 });
    // Every account's data was there to take, the mail and sites included.
    await expect(ran.getByRole("cell").nth(1)).toHaveText("Worked");
  });

  await test.step("a page of the site, from the backup", async () => {
    await serves(panel, "shop.example.com", mainPage);
    await page.goto("/web");
    await page.getByRole("main").getByRole("link", { name: /^shop/ }).first().click();
    await expect(page.getByRole("heading", { level: 1, name: "shop" })).toBeVisible();
    await page.getByRole("tab", { name: "Files" }).click();
    const files = page.getByRole("tabpanel", { name: "Files" });
    await files.getByRole("button", { name: "releases", exact: true }).click();
    await files.getByRole("button", { name: "r1", exact: true }).click();
    await files.getByRole("button", { name: "Actions for index.html" }).click();
    await page.getByRole("menuitem", { name: "Move to the trash" }).click();
    await page.getByRole("alertdialog", { name: "Move index.html to the trash?" }).getByRole("button", { name: "Move to the trash" }).click();
    await serves(panel, "shop.example.com", /^404 /);

    await page.getByRole("tab", { name: "Backups" }).click();
    await page.getByRole("tabpanel", { name: "Backups" }).getByRole("link", { name: "Restore" }).click();
    await expect(page.getByText("Showing one resource's or account's restore points.")).toBeVisible();
    const held = page.getByRole("main");
    await held.getByRole("button", { name: "shop", exact: true }).click();
    await held.getByRole("button", { name: "releases", exact: true }).click();
    await held.getByRole("button", { name: "r1", exact: true }).click();
    await page.getByRole("checkbox", { name: "Choose index.html" }).check();
    await page.getByRole("button", { name: "Restore 1 thing" }).click();
    await applyPreview(page, "Restore 1 thing");
    const row = await restored(page, "1 file or folder");
    await expect(row).toContainText("1 file");
    await serves(panel, "shop.example.com", mainPage);
  });

  await test.step("a database, from its dump", async () => {
    await page.goto("/databases/databases");
    await page.getByRole("main").getByRole("link", { name: "acme_shop" }).first().click();
    await page.getByRole("tab", { name: "Backups" }).click();
    await page.getByRole("tabpanel", { name: "Backups" }).getByRole("link", { name: "Restore" }).click();
    await page.getByRole("checkbox", { name: "Choose acme_shop" }).check();
    await page.getByRole("button", { name: "Restore 1 thing" }).click();
    await applyPreview(page, "Restore 1 thing");
    const row = await restored(page, "1 resource");
    await row.getByRole("link", { name: "Log" }).click();
    await expect(page.getByRole("log")).toContainText("Load the dump of acme_shop");
  });
});
