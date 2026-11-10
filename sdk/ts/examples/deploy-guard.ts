/**
 * The deploy guard, written with the TypeScript SDK. It refuses deploys of
 * a site labelled deploy-freeze: with true, or no value, until the label is
 * taken off, and with a date such as 2026-12-24 until the end of that day in
 * UTC. The official add-on in addons/deploy-guard does the same in Go.
 *
 *     node examples/deploy-guard.ts manifest > addon.yaml
 *     node examples/deploy-guard.ts --socket /tmp/guard.sock
 */
import { fileURLToPath } from "node:url";
import { Addon, deny } from "../src/index.ts";

export const freezeLabel = "deploy-freeze";

export const addon = new Addon({
  id: "deploy-guard",
  name: "Deploy guard",
  version: "1.0.0",
  license: "AGPL-3.0-or-later",
  source: "https://github.com/vilanobeachflorida/racksail/tree/main/sdk/ts/examples",
  author: "Racksail maintainers",
  description: "Refuses deploys of sites labelled deploy-freeze, until the label is taken off or until the date it names.",
  permissions: { read: [{ kind: "web.site", labels: true }], resources: { cpu: "5%", memoryMB: 32 } },
});

/** Says why a deploy can't run while a site's freeze label has value, or nothing when it can. */
export function frozen(value: string, now: Date): string | undefined {
  if (value === "" || value === "true") return `Deploys of this site are frozen: it is labelled ${freezeLabel}. Take the label off to deploy.`;
  if (value === "false") return undefined;
  const day = /^\d{4}-\d{2}-\d{2}$/.test(value) ? new Date(value + "T00:00:00Z") : undefined;
  if (!day || Number.isNaN(day.getTime())) {
    return `Deploys of this site are frozen: it is labelled ${freezeLabel}=${value}, which is neither true nor a date such as 2026-12-24.`;
  }
  const end = new Date(day.getTime() + 24 * 60 * 60 * 1000);
  if (now < end) {
    const named = day.toLocaleDateString("en-GB", { day: "numeric", month: "long", year: "numeric", timeZone: "UTC" });
    return `Deploys of this site are frozen until the end of ${named} (UTC), as its ${freezeLabel} label says.`;
  }
  return undefined;
}

addon.validate("web.site.deploy.validate", (call) => {
  const labels: Record<string, string> = call.change?.["labels"] ?? {};
  if (!(freezeLabel in labels)) return;
  const reason = frozen(labels[freezeLabel] ?? "", new Date());
  if (reason) throw deny(reason);
});

if (process.argv[1] === fileURLToPath(import.meta.url)) await addon.run();
