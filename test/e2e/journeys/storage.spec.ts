import type { Page } from "@playwright/test";
import { applyPreview, turnOn } from "./flows";
import { expect, test } from "./panel";

// Storage on the simulated server's empty disks, a 1 TB NVMe and two 4 TB
// hard disks: a Btrfs mirror, and a parity array with SnapRAID, each with a
// share on it. Making a pool formats its disks, which the panel only does
// once the pool's name is typed.

/** Starts a new pool of a kind, from the storage overview. */
async function newPool(page: Page, kind: RegExp): Promise<void> {
  await page.goto("/storage");
  await expect(page.getByText("No pools yet")).toBeVisible();
  await page.getByRole("main").getByRole("link", { name: "New pool" }).click();
  await page.getByRole("radio", { name: kind }).click();
}

/** Shares a folder of a pool over SMB, which guests may read. */
async function share(page: Page, name: string, pool: string): Promise<void> {
  await page.goto("/shares");
  await page.getByRole("main").getByRole("link", { name: "Add a share" }).click();
  await page.getByRole("textbox", { name: "Name" }).fill(name);
  await expect(page.getByRole("combobox", { name: "Pool" })).toContainText(pool);
  await expect(page.getByRole("checkbox", { name: "SMB" })).toBeChecked();
  await page.getByRole("radio", { name: "Guests may read", exact: true }).click();
  await page.getByRole("button", { name: "Preview the share" }).click();
  await applyPreview(page, `Share ${name}`);
  await expect(page.getByRole("heading", { level: 1, name })).toBeVisible({ timeout: 60_000 });
  await expect(page.getByText("Ready", { exact: true })).toBeVisible({ timeout: 120_000 });
  await expect(page.getByRole("tabpanel", { name: "Overview" })).toContainText(`smb://racksail-dev/${name}`);
  await expect(page.getByRole("tabpanel", { name: "Overview" })).toContainText(`/mnt/racksail/${pool}/shares/`);
}

test("builds a Btrfs mirror on two disks and shares a folder on it", async ({ page }) => {
  await turnOn(page.request, "storage", "shares");
  await newPool(page, /^Btrfs/);
  await page.getByRole("checkbox", { name: /H0001/ }).check();
  await page.getByRole("checkbox", { name: /H0002/ }).check();
  await expect(page.getByRole("radio", { name: /^RAID 1, mirrored/ })).toBeChecked();
  await page.getByRole("textbox", { name: "Name" }).fill("tank");
  await page.getByRole("checkbox", { name: /^Make it the default pool/ }).check();
  await page.getByRole("button", { name: "Preview the change" }).click();
  await applyPreview(page);

  await expect(page.getByRole("heading", { level: 1, name: "tank" })).toBeVisible({ timeout: 60_000 });
  await expect(page.getByText("Healthy", { exact: true })).toBeVisible({ timeout: 120_000 });
  await expect(page.getByText("Mounted at /mnt/racksail/tank")).toBeVisible();
  const disks = page.getByRole("table", { name: "Disks" });
  await expect(disks.getByRole("row", { name: /^H0001 / })).toContainText("Online");
  await expect(disks.getByRole("row", { name: /^H0002 / })).toContainText("Online");

  await share(page, "Backups", "tank");
  // A Btrfs pool can snapshot a share.
  await expect(page.getByRole("heading", { level: 2, name: "Snapshots" })).toBeVisible();
});

test("builds a parity array on simulated disks and shares a folder on it", async ({ page }) => {
  await turnOn(page.request, "storage", "shares");
  await newPool(page, /^Parity pool/);
  await page.getByRole("checkbox", { name: /S0002/ }).check();
  await page.getByRole("checkbox", { name: /H0001/ }).check();
  await page.getByRole("checkbox", { name: /H0002/ }).check();
  // The parity disk must be as large as the largest data disk.
  await page.getByRole("radiogroup", { name: "What the disk H0002 is for" }).getByRole("radio", { name: "Parity" }).click();
  await page.getByRole("textbox", { name: "Name" }).fill("media");
  await page.getByRole("checkbox", { name: /^Make it the default pool/ }).check();
  await expect(page.getByText("Creating the pool formats S0002, H0001, and H0002.")).toBeVisible();
  await page.getByRole("button", { name: "Preview the change" }).click();
  await expect(page.getByRole("dialog").getByText("snapraid", { exact: true })).toBeVisible();
  await applyPreview(page);

  await expect(page.getByRole("heading", { level: 1, name: "media" })).toBeVisible({ timeout: 60_000 });
  await expect(page.getByText("Healthy", { exact: true })).toBeVisible({ timeout: 120_000 });
  await expect(page.getByText("One parity disk: the files of one failed disk can be rebuilt")).toBeVisible();
  const disks = page.getByRole("table", { name: "Disks" });
  await expect(disks.getByRole("row", { name: /^S0002 disk1 / })).toContainText("Data");
  await expect(disks.getByRole("row", { name: /^H0001 disk2 / })).toContainText("Data");
  await expect(disks.getByRole("row", { name: /^H0002 parity1 / })).toContainText("Parity");

  await share(page, "Media", "media");
});
