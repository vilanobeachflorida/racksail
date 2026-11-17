// What the SDK's tests share: the manifest of the add-on they build, and
// an add-on that starts from it.
import { Addon, type Logger, type ManifestInput } from "../src/index.ts";

export const manifest: ManifestInput = {
  id: "site-helper", name: "Site helper", version: "1.0.0", license: "AGPL-3.0-or-later",
  source: "https://example.com/site-helper", author: "Example Hosting", description: "Helps with sites.",
  permissions: {
    read: [{ kind: "web.site", fields: ["domains"], labels: true }],
    write: [{ kind: "backups.policy", fields: ["destinations", "retention.days"] }],
    resources: { cpu: "5%", memoryMB: 32 },
  },
};

/** Logs errors, but not the warnings refusals the tests expect are logged as. */
export const quiet: Logger = { warn: () => undefined, error: (m, e) => console.error(m, e) };

/** Returns an add-on with nothing registered, from the manifest with extra fields. */
export function bare(extra: Partial<ManifestInput> = {}): Addon {
  const addon = new Addon({ ...structuredClone(manifest), ...extra });
  addon.log = quiet;
  return addon;
}
