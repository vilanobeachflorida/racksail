import type { Locator, Page } from "@playwright/test";

/**
 * Where a module's row in the sidebar goes, for the modules whose rows the
 * journeys look for: the sidebar has a row for a module while it is on, and
 * none once it is off.
 */
export const sidebarRows: Record<string, string> = {
  automations: "/automations",
  backups: "/backups",
  containers: "/containers",
  databases: "/databases",
  dns: "/dns",
  files: "/files",
  hosting: "/hosting/customers",
  mail: "/mail",
  marketplace: "/marketplace",
  monitoring: "/monitoring",
  network: "/network",
  performance: "/performance",
  shares: "/shares",
  storage: "/storage",
  vms: "/vms",
  web: "/web",
};

/** The sidebar's row for a module, which links to its first screen. */
export function sidebarRow(page: Page, module: string): Locator {
  const to = sidebarRows[module];
  if (!to) {
    throw new Error(`no row of the sidebar is known for ${module}`);
  }
  return sidebarLink(page, to);
}

/** The sidebar's link to an address, a module's row before its pages. */
export function sidebarLink(page: Page, to: string): Locator {
  return page.getByRole("navigation", { name: "Main" }).locator(`a[href="${to}"]`).first();
}
