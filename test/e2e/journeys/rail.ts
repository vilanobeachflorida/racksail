import type { Locator, Page } from "@playwright/test";

/**
 * Where a module's first entry in the rail goes, for the modules whose
 * entries the journeys look for: the rail shows a module's entries while
 * it is on, and none once it is off.
 */
export const railEntries: Record<string, string> = {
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

/** The rail's link to a module's first screen. */
export function railEntry(page: Page, module: string): Locator {
  const to = railEntries[module];
  if (!to) {
    throw new Error(`no rail entry is known for ${module}`);
  }
  return page.getByRole("navigation", { name: "Main" }).locator(`a[href="${to}"]`).first();
}
