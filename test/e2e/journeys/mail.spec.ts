import type { Locator, Page } from "@playwright/test";
import { accountZone, applyPreview, choose, openAccount, turnOn } from "./flows";
import { expect, test } from "./panel";

// Mail: a domain whose records this server's DNS keeps, a mailbox at it,
// and the deliverability checklist, which asks the world what it sees of
// the domain and offers fixes. racksail dev's world is a simulated one,
// whose only name server is the simulated server's own.

/** A check on the deliverability checklist, by its title. */
function check(page: Page, title: string): Locator {
  return page
    .getByRole("main")
    .getByRole("listitem")
    .filter({ has: page.getByText(title, { exact: true }) });
}

test("adds a mail domain and a mailbox, and checks and fixes the domain's deliverability", async ({ page }) => {
  await turnOn(page.request, "dns", "mail");
  const acme = await openAccount(page.request, "acme", "Acme");
  await accountZone(page.request, acme, "example.com");

  await test.step("a mail domain whose records this server's DNS keeps", async () => {
    await page.goto("/mail/domains/new");
    await choose(page, page.getByRole("combobox", { name: /^Account/ }), "Acme");
    await page.getByRole("textbox", { name: /^Domain/ }).fill("example.com");
    await expect(page.getByRole("radio", { name: "Keep them in this server's DNS" })).toBeChecked();
    await page.getByRole("button", { name: "Preview the change" }).click();
    await applyPreview(page);
    await expect(page.getByRole("heading", { level: 1, name: "example.com" })).toBeVisible({ timeout: 60_000 });
    await expect(page.getByText("Ready", { exact: true })).toBeVisible({ timeout: 120_000 });
    await expect(page.getByText("Kept by this server's DNS when it serves the zone")).toBeVisible();
  });

  await test.step("a mailbox", async () => {
    await page.getByRole("link", { name: "Add a mailbox" }).click();
    await expect(page.getByRole("combobox", { name: "Domain" })).toHaveText("example.com");
    await page.getByRole("textbox", { name: "Address" }).fill("jo");
    await page.getByRole("textbox", { name: "Name" }).fill("Jo Example");
    // The panel makes a password up, for whoever gives it to Jo.
    await page.getByRole("button", { name: "Make one up" }).click();
    await expect(page.getByRole("textbox", { name: /^Password/ })).not.toHaveValue("");
    await page.getByRole("button", { name: "Preview the change" }).click();
    await applyPreview(page);
    await expect(page.getByRole("heading", { level: 1, name: "jo@example.com" })).toBeVisible({ timeout: 60_000 });
    await expect(page.getByText("Jo Example")).toBeVisible();
    await expect(page.getByText("Ready", { exact: true })).toBeVisible({ timeout: 120_000 });
  });

  await test.step("the domain's deliverability, with a fix", async () => {
    await page.goto("/mail/deliverability");
    await expect(page.getByRole("combobox", { name: "Domain" })).toHaveText("example.com");
    // The world sees the records this server's DNS keeps.
    await expect(check(page, "DNS records")).toContainText("Passes", { timeout: 60_000 });
    for (const title of ["SPF", "DKIM signing", "MTA-STS", "Blocklists", "Outgoing port 25"]) {
      await expect(check(page, title)).toContainText("Passes");
    }
    // Nobody gave the simulated server's address a name.
    await expect(check(page, "Reverse DNS")).toContainText("Fails");
    // A policy that only asks for reports is the panel's to tighten.
    await expect(check(page, "DMARC")).toContainText("Could be better");
    await check(page, "DMARC").getByRole("button", { name: "Quarantine what fails DMARC" }).click();
    await applyPreview(page, "Quarantine mail that fails example.com's DMARC");
    // The check passes once the policy is the domain's, which the screen
    // reads again when the change applies. The record follows once the
    // domain's reconcile publishes it, so check again until it shows.
    await expect(check(page, "DMARC")).toContainText("Passes", { timeout: 60_000 });
    const quarantined = page.getByRole("row", { name: /^_dmarc\.example\.com TXT v=DMARC1; p=quarantine;/ });
    await expect(async () => {
      await page.getByRole("button", { name: "Check again" }).click({ timeout: 10_000 });
      await expect(quarantined).toContainText("Passes", { timeout: 5_000 });
    }).toPass({ timeout: 60_000 });
  });
});
