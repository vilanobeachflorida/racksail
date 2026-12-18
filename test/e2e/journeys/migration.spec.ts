import type { Locator, Page } from "@playwright/test";
import { page as served } from "./edge";
import { applyPreview, make, turnOn } from "./flows";
import { expect, type Panel, test } from "./panel";

// Migrations from racksail dev's simulated servers, read over SSH as root:
// a CentOS Web Panel server, whose account comes over with its sites, mail
// and databases, is previewed, switched to and finished; and an Unraid
// server, whose shares, share users, app and Windows 11 VM come over to a
// parity pool, with its Debian VM behind NAT, while its plugin, the devices
// its VMs are given and the Home Assistant VM that needs one of them stay
// behind. The root passwords are racksail dev's demo values, which the
// migration module's docs list.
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

/** What a machine's overview says of a term, such as its state. */
function machineStatus(page: Page, term: string): Locator {
  return page.getByRole("tabpanel", { name: "Overview" }).getByRole("term").filter({ hasText: new RegExp(`^${term}$`) }).locator("xpath=following-sibling::dd[1]");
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

test("migrates an Unraid server's shares, share users, app and VMs over SSH", async ({ page }) => {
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
    // Making the pool formats its disks, so it takes the name again.
    confirm: "media",
  });

  await test.step("the source, its host key confirmed, and its scan", async () => {
    await start(page, /^Unraid/, "Tower", unraid, true);
    await next(page, "Scan the source", "Scanned");
    const plan = page.getByRole("tabpanel", { name: "Plan" });
    await expect(plan.getByText(/^Share users come over turned off and without their passwords/)).toBeVisible();
    await expect(plan.getByText("The server's own: 10 of 10")).toBeVisible();
  });

  await test.step("what stays with the old server and what comes over otherwise, warned of", async () => {
    const plan = page.getByRole("tabpanel", { name: "Plan" });
    for (const warning of [
      // A plugin changes Unraid itself.
      /^The plugin unassigned\.devices doesn't come over/,
      // The old server keeps Windows 11's TPM and UEFI state, and its
      // graphics card, installer and console password stay with it.
      /^The VM Windows 11 comes over with a new TPM and new UEFI settings/,
      /^The VM Windows 11 is given the old server's PCI 0000:01:00\.0, which doesn't come with it/,
      /^The VM Windows 11 mounts \/mnt\/user\/isos\/Win11_24H2_English_x64\.iso, which doesn't come with it/,
      /^The password of the VM Windows 11's graphical console stays behind/,
      // So does Home Assistant's USB stick.
      /^The VM HomeAssistant is given the old server's USB 10c4:ea60, which doesn't come with it/,
      // Debian and Home Assistant are bridged to the old server's network,
      // which this server has no bridge onto until Racksail configures the
      // interface it reaches its network through, so they come over behind
      // NAT.
      /^Debian comes over behind NAT, since this server can't bridge onto its network/,
      /^HomeAssistant comes over behind NAT, since this server can't bridge onto its network/,
    ]) {
      await expect(plan.getByText(warning)).toBeVisible();
    }
  });

  await test.step("each share user, and Home Assistant left behind with its USB stick", async () => {
    // Home Assistant needs the USB stick the old server keeps, so it stays
    // there. Windows 11 is behind libvirt's own network, as it is behind
    // the VMs module's here.
    const plan = page.getByRole("tabpanel", { name: "Plan" });
    await plan.getByText("The server's own: 10 of 10").click();
    for (const item of ["Sam Example share users", "Jo Example share users", "Windows 11 virtual machines", "Debian virtual machines"]) {
      await expect(plan.getByRole("checkbox", { name: item })).toBeChecked();
    }
    await plan.getByRole("checkbox", { name: "HomeAssistant virtual machines" }).uncheck();
    await expect(plan.getByText("The server's own: 9 of 10")).toBeVisible();
    await plan.getByRole("button", { name: "Save the choices" }).click();
    await applyPreview(page, "Change what comes over");
    await expect(plan.getByRole("button", { name: "Save the choices" })).toBeDisabled();
    await expect(plan.getByRole("checkbox", { name: "HomeAssistant virtual machines" })).not.toBeChecked();
  });

  await test.step("the copy, the VMs' disks with it, and the import, which says what came over otherwise", async () => {
    await next(page, "Copy the data", "Copied");
    await page.getByRole("tab", { name: "Copies" }).click();
    const copies = page.getByRole("tabpanel", { name: "Copies" });
    await expect(copies.getByRole("row").filter({ hasText: /^Windows 11 virtual machines/ })).toHaveCount(1);
    await expect(copies.getByRole("row").filter({ hasText: /^Debian virtual machines/ })).toHaveCount(1);
    await expect(copies.getByRole("row").filter({ hasText: /^HomeAssistant virtual machines/ })).toHaveCount(0);
    await next(page, "Import what comes over", "Imported");
    await expect(copies.getByText("The server's own: 9 items")).toBeVisible();
    await expect(copies.getByText(/^Changed: Debian, debian's cards eth0 are behind NAT/)).toBeVisible();
  });

  await test.step("the shares, the share users, the app and the VMs here", async () => {
    await page.goto("/shares");
    for (const share of ["appdata", "domains", "isos", "photos"]) {
      await expect(page.getByRole("main").getByRole("link", { name: new RegExp(`^${share} .* Ready$`) })).toBeVisible({ timeout: 60_000 });
    }
    // The share users come without their passwords, so they are off until
    // given one.
    await page.goto("/shares/users");
    const people = page.getByRole("main");
    for (const [user, name] of [
      ["sam", "Sam Example"],
      ["jo", "Jo Example"],
    ]) {
      await expect(people.getByRole("button", { name: `More for ${user}` })).toBeVisible();
      await expect(people.getByText(name, { exact: true })).toBeVisible();
    }
    await expect(people.getByText("Turned off", { exact: true })).toHaveCount(2);
    await page.goto("/containers");
    const app = page.getByRole("table", { name: "Apps" }).getByRole("row").filter({ hasText: "uptime-kuma" });
    await expect(app).toContainText("louislam/uptime-kuma:1");
    await expect(app).toContainText("Running", { timeout: 60_000 });
    await expect(app).toContainText("Not published");
    // Windows 11 comes over stopped, with a new TPM and none of the old
    // server's devices.
    await page.goto("/vms");
    await page.getByRole("main").getByRole("link", { name: "windows-11", exact: true }).click();
    await expect(page.getByRole("heading", { level: 1, name: "windows-11" })).toBeVisible();
    await expect(machineStatus(page, "State")).toHaveText("Stopped", { timeout: 60_000 });
    await expect(machineStatus(page, "Firmware")).toHaveText("UEFI and a TPM 2.0");
    // Debian comes over behind NAT, stopped until someone starts it.
    await page.goto("/vms");
    await page.getByRole("main").getByRole("link", { name: "debian", exact: true }).click();
    await expect(page.getByRole("heading", { level: 1, name: "debian" })).toBeVisible({ timeout: 60_000 });
    await expect(machineStatus(page, "State")).toHaveText("Stopped", { timeout: 60_000 });
  });
});
