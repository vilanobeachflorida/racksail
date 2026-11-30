// @vitest-environment node
import { describe, expect, it, vi } from "vitest";
import { compressedSize } from "./bundle-budget.mjs";
import { loads, moduleBudgets, moduleChunks, moduleSizes } from "./module-budgets.mjs";

/**
 * @param {string} fileName
 * @param {Partial<import("./bundle-budget.mjs").Chunk>} [extra]
 * @returns {import("./bundle-budget.mjs").Chunk}
 */
const chunk = (fileName, extra = {}) => ({
  type: "chunk",
  fileName,
  code: `export const name = ${JSON.stringify(fileName)};`.repeat(20),
  imports: [],
  isEntry: false,
  isDynamicEntry: false,
  facadeModuleId: null,
  ...extra,
});

/** @param {string} fileName @param {string} facadeModuleId @param {string[]} [imports] */
const lazy = (fileName, facadeModuleId, imports = []) =>
  chunk(fileName, { isDynamicEntry: true, facadeModuleId, imports });

/** @type {import("./bundle-budget.mjs").Bundle} */
const bundle = {
  "index.js": chunk("index.js", {
    isEntry: true,
    facadeModuleId: "/ui/index.html",
    imports: ["shared.js"],
  }),
  "shared.js": chunk("shared.js"),
  // The shell loads every module's entry file and English messages.
  "web.js": lazy("web.js", "/ui/src/modules/web/index.ts", ["shared.js"]),
  "web-en.js": lazy("web-en.js", "/ui/src/modules/web/messages/en.json"),
  "web-de.js": lazy("web-de.js", "/ui/src/modules/web/messages/de.json"),
  // The rest, with its words, and what it imports.
  "rest.js": lazy("rest.js", "/ui/src/modules/web/rest.ts", ["shared.js", "commands.js"]),
  "commands.js": chunk("commands.js"),
  "rest-en.js": lazy("rest-en.js", "/ui/src/modules/web/messages/rest/en.json"),
  "rest-de.js": lazy("rest-de.js", "/ui/src/modules/web/messages/rest/de.json"),
  // Screens, with what they share with each other and with the rest.
  "sites.js": chunk("sites.js", {
    isDynamicEntry: true,
    facadeModuleId: "/ui/src/modules/web/screens/sites.tsx",
    imports: ["table.js", "commands.js", "shared.js"],
    viteMetadata: { importedCss: new Set(["sites.css"]) },
  }),
  "site.js": lazy("site.js", "/ui/src/modules/web/screens/site.tsx", ["table.js"]),
  "table.js": chunk("table.js"),
  "sites.css": { type: "asset", fileName: "sites.css", source: ".b{color:var(--rs-text)}" },
  "screens-de.js": lazy("screens-de.js", "/ui/src/modules/web/screens/messages/de.json"),
  "zones.js": lazy("zones.js", "C:\\ui\\src\\modules\\dns\\screens\\zones.tsx", ["missing.js"]),
  "dns-errors.js": lazy("dns-errors.js", "/ui/src/modules/dns/messages/errors/de.json"),
  "jobs.js": lazy("jobs.js", "/ui/src/app/screens/jobs.tsx", ["table.js"]),
};

const atStart = [
  /\/src\/modules\/[^/]+\/index\.tsx?$/,
  /\/src\/modules\/[^/]+\/messages\/en\.json$/,
];

/** @param {string[]} files */
const sizeOf = (files) =>
  files.reduce((sum, file) => {
    const item = bundle[file];
    return sum + compressedSize(item.type === "chunk" ? item.code : item.source);
  }, 0);

describe("the module budgets", () => {
  it("follows what a chunk imports and its styles", () => {
    expect([...loads(bundle, "sites.js")].sort()).toEqual([
      "commands.js",
      "shared.js",
      "sites.css",
      "sites.js",
      "table.js",
    ]);
  });

  it("finds each module's rest and screens, leaving the shell's files and other languages out", () => {
    expect(Object.fromEntries(moduleChunks(bundle))).toEqual({
      web: { rest: ["rest.js", "rest-en.js"], screens: ["sites.js", "site.js"] },
      dns: { rest: [], screens: ["zones.js"] },
    });
  });

  it("counts what the shell loaded once, and the rest before a module's screens", () => {
    expect(moduleSizes(bundle, atStart)).toEqual([
      { module: "dns", rest: 0, screens: [{ file: "zones.js", size: sizeOf(["zones.js"]) }] },
      {
        module: "web",
        rest: sizeOf(["rest.js", "commands.js", "rest-en.js"]),
        screens: [
          { file: "site.js", size: sizeOf(["site.js", "table.js"]) },
          { file: "sites.js", size: sizeOf(["sites.js", "table.js", "sites.css"]) },
        ],
      },
    ]);
  });

  it("fails the build when a rest or a screen is over budget and names them", () => {
    const context = {
      /** @param {string} message */
      error: (message) => {
        throw new Error(message);
      },
    };
    const run = (/** @type {{ rest: number, screen: number }} */ budgets) =>
      /** @type {Function} */ (moduleBudgets({ ...budgets, atStart }).writeBundle).call(
        context,
        {},
        bundle,
      );
    const rest = sizeOf(["rest.js", "commands.js", "rest-en.js"]);
    const sites = sizeOf(["sites.js", "table.js", "sites.css"]);
    expect(() => run({ rest: rest - 1, screen: sites })).toThrow(
      /rest loads at most .* \(web\), of a .* budget.*over budget:\n +[\d.]+ KB {2}the web module's rest$/s,
    );
    expect(() => run({ rest, screen: sites - 1 })).toThrow(
      /screens at most .* \(web, sites\.js\).*over budget:\n +[\d.]+ KB {2}sites\.js, a screen of the web module$/s,
    );
    const log = vi.spyOn(console, "log").mockImplementation(() => {});
    expect(() => run({ rest, screen: sites })).not.toThrow();
    expect(log).toHaveBeenCalledWith(
      `a module's rest loads at most ${(rest / 1000).toFixed(1)} KB compressed (web), of a ${(rest / 1000).toFixed(1)} KB budget, ` +
        `and one of its screens at most ${(sites / 1000).toFixed(1)} KB (web, sites.js), of ${(sites / 1000).toFixed(1)} KB.`,
    );
  });
});
