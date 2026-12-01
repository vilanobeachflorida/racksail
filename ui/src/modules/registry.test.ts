import { existsSync, readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { emptyPanelKinds } from "@/test/empty-panel";
import { trackedFiles } from "../../scripts/tracked.mjs";
import { isModuleId, loadModules, moduleIds, moduleRegistry } from "./registry";
import { hasRest } from "./types";

const repo = join(dirname(fileURLToPath(import.meta.url)), "..", "..", "..");

/**
 * The modules' directories among files, by their paths in the repository:
 * every directory under modules/ but all, which imports them. Hidden
 * directories, such as another checkout's, aren't modules.
 */
function moduleDirectories(files: readonly string[]): string[] {
  const dirs = new Set<string>();
  for (const file of files) {
    const [top, dir, ...rest] = file.split("/");
    if (top === "modules" && dir && rest.length > 0 && dir !== "all" && !dir.startsWith(".")) {
      dirs.add(dir);
    }
  }
  return [...dirs].sort();
}

/** The files git tracks under modules/, so directories it doesn't track don't count either. */
function trackedModuleFiles(): string[] {
  return trackedFiles(join(repo, "modules")).map((file) => `modules/${file}`);
}

/** A module's English catalog: its entry's, or with "rest" its rest's. */
function catalog(id: string, part: "entry" | "rest" = "entry"): Record<string, string> {
  const file = part === "rest" ? "messages/rest/en.json" : "messages/en.json";
  return JSON.parse(readFileSync(join(repo, "ui/src/modules", id, file), "utf8"));
}

/** The ids of the messages a part of a module names, wherever they are in it. */
function messageIdsIn(value: unknown, found = new Set<string>()): Set<string> {
  if (typeof value !== "object" || value === null) {
    return found;
  }
  const keys = Object.keys(value);
  const id = (value as { id?: unknown }).id;
  if (typeof id === "string" && keys.every((k) => ["id", "defaultMessage"].includes(k))) {
    found.add(id);
    return found;
  }
  for (const item of Object.values(value)) {
    messageIdsIn(item, found);
  }
  return found;
}

function manifestName(id: string): string {
  const manifest = readFileSync(join(repo, "modules", id, "manifest.yaml"), "utf8");
  return manifest.match(/^name: (.+)$/m)?.[1] ?? "";
}

describe("module registry", () => {
  it("lists the Go modules in the same order", () => {
    const allGo = readFileSync(join(repo, "modules/all/all.go"), "utf8");
    const goIds = [
      ...(allGo.match(/var IDs = \[\]string\{([^}]*)\}/)?.[1] ?? "").matchAll(/"([a-z]+)"/g),
    ].map((m) => m[1]);
    expect(moduleIds).toEqual(goIds);
    expect([...moduleIds].sort()).toEqual(moduleDirectories(trackedModuleFiles()));
    expect(Object.keys(moduleRegistry)).toEqual([...moduleIds]);
  });

  it("counts the directories git tracks under modules/, not hidden or stray ones", () => {
    expect(
      moduleDirectories([
        "modules/web/manifest.yaml",
        "modules/web/web.go",
        "modules/dns/manifest.yaml",
        "modules/all/all.go",
        "modules/README.md",
        "modules/.wip/manifest.yaml",
        "ui/src/modules/web/index.ts",
      ]),
    ).toEqual(["dns", "web"]);
  });

  it("knows which ids are modules", () => {
    expect(isModuleId("web")).toBe(true);
    expect(isModuleId("toString")).toBe(false);
    expect(isModuleId("all")).toBe(false);
  });

  it("loads every entry, each describing its own module", async () => {
    const modules = await loadModules();
    expect(modules.map((m) => m.id)).toEqual([...moduleIds]);
    for (const module of modules) {
      const messages = catalog(module.id);
      expect(Object.hasOwn(messages, module.name.id as string), `${module.id} name`).toBe(true);
      expect(messages[`${module.id}.name`]).toBe(manifestName(module.id));
      // Every bundled module keeps what the first screen doesn't show in
      // its rest.
      expect(hasRest(module), `${module.id} has a rest`).toBe(true);
      if (hasRest(module)) {
        const { default: rest } = await module.rest();
        // The modules page describes a module that's off by its rest's
        // words under this id, without loading its rest.
        expect(rest.description.id, `${module.id} description`).toBe(`${module.id}.description`);
        expect(Object.hasOwn(catalog(module.id, "rest"), rest.description.id as string)).toBe(true);
        expect(rest.icon).toBeTruthy();
      }
    }
  });

  it("keeps in each entry's catalog the words of what the entry names, and only those", async () => {
    for (const module of await loadModules()) {
      if (hasRest(module)) {
        const { rest: _rest, ...start } = module;
        expect(Object.keys(catalog(module.id)).sort(), module.id).toEqual(
          [...messageIdsIn(start)].sort(),
        );
      }
    }
  });

  it("has the words of what each rest names in the module's catalogs", async () => {
    for (const module of await loadModules()) {
      if (hasRest(module)) {
        const { default: rest } = await module.rest();
        const words = { ...catalog(module.id), ...catalog(module.id, "rest") };
        for (const id of messageIdsIn(rest)) {
          expect(Object.hasOwn(words, id), `${id} in ${module.id}`).toBe(true);
        }
      }
    }
  });

  it("checks every screen of each module, as a new server shows them", () => {
    for (const id of moduleIds) {
      expect(
        existsSync(join(repo, "ui/src/modules", id, "screens.test.tsx")),
        `${id}/screens.test.tsx`,
      ).toBe(true);
    }
  });

  // The resources screen, the command bar, the generic screens and change
  // previews name kinds with these wherever they show, so they're in the
  // catalogs that load with the module rather than with its screens.
  it("names each of a module's kinds in the catalogs the shell loads", () => {
    for (const id of moduleIds) {
      const words = { ...catalog(id), ...catalog(id, "rest") };
      for (const { name } of emptyPanelKinds(id)) {
        for (const part of ["title", "plural", "noun", "nouns"]) {
          const key = `${id}.kinds.${name.slice(name.indexOf(".") + 1)}.${part}`;
          expect(Object.hasOwn(words, key), key).toBe(true);
        }
      }
    }
  });

  it("loads only the modules asked for", async () => {
    const modules = await loadModules(["dns", "web"]);
    expect(modules.map((m) => m.id)).toEqual(["dns", "web"]);
  });

  it("keeps each module's messages under its own id", () => {
    for (const id of moduleIds) {
      for (const key of Object.keys({ ...catalog(id), ...catalog(id, "rest") })) {
        expect(key.startsWith(`${id}.`) || key.startsWith(`error.${id}.`), `${key} in ${id}`).toBe(
          true,
        );
      }
    }
  });
});
