import type { Page } from "@playwright/test";
import { applyPreview, turnOn } from "./flows";
import { expect, test } from "./panel";

// Virtual machines: a Debian 13 machine from its cloud image, set up by
// cloud-init, started once it is made, then stopped and started again.

/** What the machine's overview says of a term, such as its state. */
function status(page: Page, term: string) {
  return page.getByRole("tabpanel", { name: "Overview" }).getByRole("term").filter({ hasText: new RegExp(`^${term}$`) }).locator("xpath=following-sibling::dd[1]");
}

test("creates a virtual machine from a template, then stops and starts it", async ({ page }) => {
  await turnOn(page.request, "vms");
  await page.goto("/vms");
  await expect(page.getByText("No machines yet")).toBeVisible();
  await page.getByRole("main").getByRole("link", { name: "New machine" }).first().click();

  await page.getByRole("button", { name: /^Debian 13 Debian 13 \(trixie\)/ }).click();
  await page.getByRole("button", { name: "Next" }).click();
  await page.getByRole("textbox", { name: "Name" }).fill("web1");
  await expect(page.getByRole("spinbutton", { name: "CPUs" })).toHaveValue("2");
  await page.getByRole("spinbutton", { name: "Memory, in MiB" }).fill("4096");
  await expect(page.getByText("That is 4 GiB.")).toBeVisible();
  await page.getByRole("button", { name: "Next" }).click();
  await page.getByRole("textbox", { name: "User" }).fill("dana");
  await page.getByRole("textbox", { name: "Time zone" }).fill("UTC");
  await page.getByRole("textbox", { name: "Packages" }).fill("nginx");
  await page.getByRole("button", { name: "Next" }).click();
  await page.getByRole("button", { name: "Preview the machine" }).click();
  await applyPreview(page, "Make web1");

  await expect(page.getByRole("heading", { level: 1, name: "web1" })).toBeVisible({ timeout: 60_000 });
  await expect(status(page, "State")).toHaveText("Running", { timeout: 120_000 });
  await expect(status(page, "Guest")).toHaveText("Debian");
  await expect(status(page, "Made from")).toContainText("debian/13/cloud");
  await expect(status(page, "Memory")).toHaveText("4 GiB");
  // It is behind the server, on the network the VMs module makes.
  await expect(status(page, "Addresses")).toContainText(/10\.64\.0\.\d+\/24/);

  // An action's dialog follows what it does until it is done.
  await page.getByRole("button", { name: "Stop", exact: true }).click();
  const stop = page.getByRole("dialog", { name: "Stop" });
  await stop.getByRole("button", { name: "Preview the change" }).click();
  await applyPreview(page);
  await expect(stop.getByText("Done", { exact: true })).toBeVisible({ timeout: 120_000 });
  await stop.getByRole("button", { name: "Close" }).first().click();
  await expect(status(page, "State")).toHaveText("Stopped", { timeout: 60_000 });

  await page.getByRole("button", { name: "Start", exact: true }).click();
  const start = page.getByRole("dialog", { name: "Start" });
  await applyPreview(page);
  await expect(start.getByText("Done", { exact: true })).toBeVisible({ timeout: 120_000 });
  await start.getByRole("button", { name: "Close" }).first().click();
  await expect(status(page, "State")).toHaveText("Running", { timeout: 60_000 });
});
