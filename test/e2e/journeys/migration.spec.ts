import type { Locator, Page } from "@playwright/test";
import { page as served } from "./edge";
import { applyPreview, make, turnOn } from "./flows";
import { expect, type Panel, test } from "./panel";

// Migrations from racksail dev's simulated servers, read over SSH as root:
// a CentOS Web Panel server, whose account comes over with its sites, mail
// and databases, is previewed, switched to and finished; and an Unraid
// server, whose shares, share user and app come over to a parity pool. The
// root passwords are racksail dev's demo values, which the migration
// module's docs list.
const cwp = { address: "192.0.2.10", password: "demo-cwp-password" };
const unraid = { address: "192.0.2.40", password: "demo-unraid-password" };

/**
 * Starts a migration from a source over SSH, the server's host key
 * confirmed, choosing SSH for a source that is read in more than one way.
 */
async function start(page: Page, source: RegExp, name: string, from: { address: string; password: string }, ways = false): Promise<void> {
  await page.goto("/migration/new");
  await page.getByRole("radio", { name: source }).check();
  if (ways) {
    await page.getByRole("radio", { name: /^Over SSH/ }).check();
  }
  await page.getByRole("textbox", { name: "Name" }).fill(name);
  await page.getByRole("textbox", { name: "Server" }).fill(from.address);
  await page.getByRole("textbox", { name: "Password" }).fill(from.password);
  await page.getByRole("button", { name: "Look up its host key" }).click();
  await page.getByRole("checkbox", { name: "The fingerprint matches what the server shows" }).check();
  await page.getByRole("button", { name: "Create the migration" }).click();
  await applyPreview(page);
  await expect(page.getByRole("heading", { level: 1, name })).toBeVisible({ timeout: 60_000 });
  await expect(stage(page, "Not scanned")).toBeVisible();
}

/** The stage the migration's header says it is at. */
function stage(page: Page, name: string): Locator {
  return page.getByRole("main").getByText(name, { exact: true }).first();
}

/** Takes the step the migration's header offers next, and waits for the stage it leads to. */
async function next(page: Page, step: string, reached: string): Promise<void> {
  await page.getByRole("button", { name: step, exact: true }).first().click();
  await applyPreview(page);
  await expect(stage(page, reached)).toBeVisible({ timeout: 120_000 });
}

async function serves(panel: Panel, host: string, text: string | RegExp): Promise<void> {
  await expect.poll(() => served(panel, host), { timeout: 60_000, message: `${host} serves ${text}` }).toMatch(text);
}

test("migrates a CentOS Web Panel server's account, previews it, switches and finishes", async ({ page, panel }) => {
  test.setTimeout(8 * 60_000);
  await turnOn(page.request, "migration", "web", "dns", "databases", "mail");

  await test.step("the source, its host key confirmed", async () => {
    await start(page, /^CentOS Web Panel/, "Old CWP", cwp);
  });

  await test.step("the scan, and its plan", async () => {
    await next(page, "Scan the source", "Scanned");
    const plan = page.getByRole("tabpanel", { name: "Plan" });
    await expect(plan.getByRole("row").filter({ hasText: "demo" }).first()).toBeVisible();
  });

  await test.step("the copy and the import", async () => {
    await next(page, "Copy the data", "Copied");
    await next(page, "Import the accounts", "Imported");
    await page.getByRole("tab", { name: "Copies" }).click();
    await expect(page.getByRole("tabpanel", { name: "Copies" })).toContainText("1 account");
  });

  let preview = "";
  await test.step("a preview of a site before its domain moves", async () => {
    await page.getByRole("tab", { name: "Previews" }).click();
    const link = page.getByRole("tabpanel", { name: "Previews" }).getByRole("link", { name: /Open blog\.demo\.example\.com$/ });
    await expect(link).toBeVisible({ timeout: 60_000 });
    preview = new URL((await link.getAttribute("href")) ?? "").host;
    expect(preview).toMatch(/\.racksail-dev\.racksail\.test$/);
    await serves(panel, preview, /^200 [\s\S]*The demo blog\./);
  });

  await test.step("the switch, and the name servers to delegate to", async () => {
    await page.getByRole("tab", { name: "Switch" }).click();
    const tab = page.getByRole("tabpanel", { name: "Switch" });
    await tab.getByRole("button", { name: "Switch to this server" }).click();
    await applyPreview(page);
    await expect(stage(page, "Switched")).toBeVisible({ timeout: 120_000 });
    await expect(tab.getByRole("status")).toContainText("Switched at");
    await expect(tab.getByRole("heading", { name: "Delegate the domains to these name servers at their registrar" })).toBeVisible();
    await expect(tab.getByRole("listitem").filter({ hasText: /^ns1\.racksail\.test$/ })).toBeVisible();
    await expect(tab.getByRole("listitem").filter({ hasText: /^ns2\.racksail\.test$/ })).toBeVisible();
  });

  await test.step("the end, the previews gone and the site still served", async () => {
    await next(page, "Finish", "Finished");
    await serves(panel, preview, /^404 /);
    await serves(panel, "blog.demo.example.com", /^200 [\s\S]*The demo blog\./);
  });
});

test("migrates an Unraid server's shares, share user, app and VM over SSH", async ({ page }) => {
  test.setTimeout(8 * 60_000);
  await turnOn(page.request, "migration", "storage", "shares", "containers", "vms");
  // Shares come over to the default pool, which the storage journey builds
  // in the panel.
  await make(page.request, "/api/v1/storage/pools", "storage.pool", {
    scope: { level: "server" },
    spec: {
      name: "media",
      type: "parity",
      fileSystem: "xfs",
      disks: [
        { serial: "S0002", role: "data" },
        { serial: "H0001", role: "data" },
        { serial: "H0002", role: "parity" },
      ],
      default: true,
    },
  });

  await test.step("the source, its host key confirmed, and its scan", async () => {
    await start(page, /^Unraid/, "Tower", unraid, true);
    await next(page, "Scan the source", "Scanned");
    const plan = page.getByRole("tabpanel", { name: "Plan" });
    await expect(plan.getByText(/^Share users come over without their passwords/)).toBeVisible();
    await expect(plan.getByText("The server's own: 7 of 7")).toBeVisible();
  });

  await test.step("the virtual machine, behind NAT until this server bridges onto its network", async () => {
    // The VM is bridged to the old server's network, which this server has
    // no bridge onto until Racksail configures the interface it reaches its
    // network through, so the plan says it comes over behind NAT.
    const plan = page.getByRole("tabpanel", { name: "Plan" });
    await expect(plan.getByText(/^Debian comes over behind NAT, since this server can't bridge onto its network/)).toBeVisible();
  });

  await test.step("the copy and the import, which says what came over otherwise", async () => {
    await next(page, "Copy the data", "Copied");
    await next(page, "Import the accounts", "Imported");
    await page.getByRole("tab", { name: "Copies" }).click();
    await expect(page.getByRole("tabpanel", { name: "Copies" }).getByText(/^Changed: Debian, debian's cards eth0 are behind NAT/)).toBeVisible();
  });

  await test.step("the virtual machine here, stopped until someone starts it", async () => {
    await page.goto("/vms");
    await page.getByRole("main").getByRole("link", { name: "debian", exact: true }).click();
    await expect(page.getByRole("heading", { level: 1, name: "debian" })).toBeVisible({ timeout: 60_000 });
    const state = page.getByRole("tabpanel", { name: "Overview" }).getByRole("term").filter({ hasText: /^State$/ }).locator("xpath=following-sibling::dd[1]");
    await expect(state).toHaveText("Stopped", { timeout: 60_000 });
  });

  await test.step("the shares, the share user and the app here", async () => {
    await page.goto("/shares");
    for (const share of ["appdata", "domains", "isos", "photos"]) {
      await expect(page.getByRole("main").getByRole("link", { name: new RegExp(`^${share} .* Ready$`) })).toBeVisible({ timeout: 60_000 });
    }
    // The share user comes without a password, so it is off until given one.
    await page.goto("/shares/users");
    const people = page.getByRole("main");
    await expect(people.getByRole("button", { name: "More for sam" })).toBeVisible();
    await expect(people.getByText("Sam Example", { exact: true })).toBeVisible();
    await expect(people.getByText("Turned off", { exact: true })).toBeVisible();
    await page.goto("/containers");
    const app = page.getByRole("table", { name: "Apps" }).getByRole("row").filter({ hasText: "uptime-kuma" });
    await expect(app).toContainText("louislam/uptime-kuma:1");
    await expect(app).toContainText("Running", { timeout: 60_000 });
    await expect(app).toContainText("Not published");
  });
});
