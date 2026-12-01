import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { loadModules } from "@/modules/registry";
import { hasRest } from "@/modules/types";
import { renderApp } from "@/test/render";
import { manifests, specApi } from "@/test/spec-api";
import { trackedFiles } from "../../../scripts/tracked.mjs";

/*
 * Every module's own settings, as its manifest declares them, show on one
 * of the module's settings pages, each under the label its catalogs give
 * it: the pseudo-locale sweeps check that what those pages show comes from
 * a catalog, but only of the pages there are.
 */

const modules = join(dirname(fileURLToPath(import.meta.url)), "..", "..", "modules");

interface Schema {
  type?: string;
  properties?: Record<string, Schema>;
  items?: Schema;
}

/** Every field of a module's settings, by its path as the catalogs name it. */
function paths(schema: Schema, prefix = ""): string[] {
  return Object.entries(schema.properties ?? {}).flatMap(([key, field]) => {
    const path = `${prefix}${key}`;
    if (field.type === "array" && field.items?.properties) {
      return [path, ...paths(field.items, `${path}[].`)];
    }
    return [path, ...paths(field, `${path}.`)];
  });
}

/** Every word of a module's catalogs in English, wherever in the module they load. */
function words(id: string): Record<string, string> {
  return Object.assign(
    {},
    ...trackedFiles(join(modules, id))
      .filter((file) => /(^|\/)en\.json$/.test(file))
      .map((file) => JSON.parse(readFileSync(join(modules, id, file), "utf8"))),
  );
}

/** What a settings page shows once it has loaded. */
async function shown(path: string): Promise<string> {
  const { unmount } = renderApp(specApi(), path);
  try {
    await waitFor(
      () => {
        expect(document.querySelector("main")?.textContent?.trim()).toBeTruthy();
        expect(document.querySelector("[data-slot='skeleton'], [aria-busy='true']")).toBeNull();
      },
      { timeout: 15_000 },
    );
    return document.querySelector("main")?.textContent ?? "";
  } finally {
    unmount();
  }
}

const settled = Object.entries(manifests).filter(
  ([, manifest]) => Object.keys((manifest.settings as Schema | undefined)?.properties ?? {}).length,
);

describe("every module's own settings", () => {
  it("are those of the modules whose manifests declare some", () => {
    expect(settled.map(([id]) => id)).toEqual(expect.arrayContaining(["automations", "hosting"]));
  });

  it.each(settled)(
    "%s shows its settings on a settings page of its own",
    { timeout: 60_000 },
    async (id, manifest) => {
      const [module] = await loadModules([id as never]);
      const rest = module && hasRest(module) ? (await module.rest()).default : module;
      const pages = rest?.settings ?? [];
      expect(pages, `${id} has no settings page`).not.toEqual([]);
      const catalog = words(id);
      const labels = paths(manifest.settings as Schema).map((path) => {
        const label = catalog[`${id}.settings.fields.${path}`];
        expect(label, `${id}.settings.fields.${path} in ${id}'s catalogs`).toBeTruthy();
        return label as string;
      });
      const texts = [];
      for (const page of pages) {
        texts.push(await shown(`/settings/${id}/${page.id}`));
      }
      const missing = (text: string) => labels.filter((label) => !text.includes(label));
      const best = texts.map(missing).sort((a, b) => a.length - b.length)[0] ?? labels;
      expect(best, `settings of ${id} that none of its settings pages shows`).toEqual([]);
    },
  );
});
