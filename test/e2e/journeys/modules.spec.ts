import type { Page } from "@playwright/test";
import { applyPreview, choose, moduleOn, moduleState } from "./flows";
import { expect, test } from "./panel";
import { sidebarRow } from "./sidebar";

// Turning modules on and off on the modules page, alone and a profile at a
// time, with the sidebar following each change as it applies.

/** A module's card: a group in its category's section, which may share its name. */
function moduleCard(page: Page, name: string) {
  return page.getByRole("group", { name, exact: true });
}

test("turns modules on and off, and the sidebar follows", async ({ page }) => {
  await page.goto("/settings/modules");
  await expect(page.getByRole("heading", { level: 1, name: "Modules" })).toBeVisible();
  const vms = moduleCard(page, "Virtual machines");
  await expect(sidebarRow(page, "vms")).toHaveCount(0);

  await test.step("on", async () => {
    await vms.getByRole("button", { name: "Turn on", exact: true }).click();
    await applyPreview(page);
    await expect.poll(() => moduleOn(page.request, "vms"), { timeout: 60_000 }).toBe(true);
    await expect(vms.getByText("On", { exact: true })).toBeVisible();
    await expect(sidebarRow(page, "vms")).toBeVisible();
    await sidebarRow(page, "vms").click();
    await expect(page.getByRole("heading", { level: 1, name: "Machines" })).toBeVisible();
  });

  await test.step("off", async () => {
    await page.goto("/settings/modules");
    await vms.getByRole("button", { name: "Turn off", exact: true }).click();
    await applyPreview(page);
    await expect.poll(() => moduleState(page.request, "vms"), { timeout: 60_000 }).toBe("off");
    await expect(vms.getByRole("button", { name: "Turn on", exact: true })).toBeVisible();
    await expect(sidebarRow(page, "vms")).toHaveCount(0);
    // Its screens go with it.
    await page.goto("/vms");
    await expect(page.getByRole("heading", { level: 1, name: "Machines" })).toHaveCount(0);
  });

  await test.step("a profile at a time", async () => {
    await page.goto("/settings/modules");
    await choose(page, page.getByRole("combobox", { name: "Profile" }), /^Mail server/);
    await page.getByRole("button", { name: "Preview turning it on" }).click();
    await applyPreview(page, "Turn on the Mail server profile");
    for (const module of ["dns", "mail", "backups", "monitoring"]) {
      await expect.poll(() => moduleOn(page.request, module), { timeout: 60_000, message: `${module} is on` }).toBe(true);
    }
    await expect(sidebarRow(page, "mail")).toBeVisible();
    await expect(sidebarRow(page, "dns")).toBeVisible();
  });
});
