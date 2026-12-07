// @vitest-environment node
import { describe, expect, it, vi } from "vitest";
import { compressedSize, firstLoad } from "./bundle-budget.mjs";
import {
  lazyParts,
  loads,
  moduleBudgets,
  moduleChunks,
  moduleGraph,
  moduleSizes,
  screenLoads,
} from "./module-budgets.mjs";

/**
 * @typedef {import("./bundle-budget.mjs").Bundle} Bundle
 * @typedef {import("./bundle-budget.mjs").Chunk & { dynamicImports?: string[] }} Chunk
 * @typedef {import("./module-budgets.mjs").ModuleInfo} ModuleInfo
 */

/**
 * @param {string} fileName
 * @param {Partial<Chunk>} [extra]
 * @returns {Chunk}
 */
const chunk = (fileName, extra = {}) => ({
  type: "chunk",
  fileName,
  code: `export const name = ${JSON.stringify(fileName)};`.repeat(20),
  imports: [],
  isEntry: false,
  isDynamicEntry: false,
  facadeModuleId: null,
  moduleIds: extra.facadeModuleId ? [extra.facadeModuleId] : [],
  ...extra,
});

/**
 * @param {string} fileName
 * @param {string} facadeModuleId
 * @param {string[]} [imports]
 * @param {Partial<Chunk>} [extra]
 */
const lazy = (fileName, facadeModuleId, imports = [], extra = {}) =>
  chunk(fileName, { isDynamicEntry: true, facadeModuleId, imports, ...extra });

/** @type {Bundle} */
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
  "site.js": lazy("site.js", "/ui/src/modules/web/screens/site.tsx", ["table.js", "catalog.js"]),
  "table.js": chunk("table.js"),
  // The screens' words, which load as a screen that asks for them renders.
  "catalog.js": chunk("catalog.js", { dynamicImports: ["screens-en.js", "screens-de.js"] }),
  "screens-en.js": chunk("screens-en.js", {
    isDynamicEntry: true,
    facadeModuleId: "/ui/src/modules/web/screens/messages/en.json",
    code: JSON.stringify(
      Object.fromEntries(
        Array.from({ length: 200 }, (_, i) => [`web.${i}`, `Word ${(i * 7919) % 10007}`]),
      ),
    ),
  }),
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

/** What a build that knows nothing more of its modules than their chunks says. */
const unknown = () => null;

/** @param {Bundle} of @param {string[]} files */
const sizeIn = (of, files) =>
  files.reduce((sum, file) => {
    const item = of[file];
    return sum + compressedSize(item.type === "chunk" ? item.code : item.source);
  }, 0);

/** @param {string[]} files */
const sizeOf = (files) => sizeIn(bundle, files);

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

  it("finds each module's rest, words and screens, leaving the shell's files and other languages out", () => {
    expect(Object.fromEntries(moduleChunks(bundle))).toEqual({
      web: {
        rest: ["rest.js", "rest-en.js"],
        words: ["screens-en.js"],
        screens: ["sites.js", "site.js"],
      },
      dns: { rest: [], words: [], screens: ["zones.js"] },
    });
  });

  it("adds to a screen the module's words it loads lazily, and no other language's", () => {
    const graph = moduleGraph(bundle, unknown);
    expect([...screenLoads(bundle, "site.js", ["screens-en.js"], graph)].sort()).toEqual([
      "catalog.js",
      "screens-en.js",
      "site.js",
      "table.js",
    ]);
    expect([...screenLoads(bundle, "sites.js", ["screens-en.js"], graph)]).not.toContain(
      "screens-en.js",
    );
  });

  it("counts what the shell loaded once, and the rest before a module's screens", () => {
    expect(moduleSizes(bundle, atStart, unknown)).toEqual([
      { module: "dns", rest: 0, screens: [{ file: "zones.js", size: sizeOf(["zones.js"]) }] },
      {
        module: "web",
        rest: sizeOf(["rest.js", "commands.js", "rest-en.js"]),
        screens: [
          { file: "site.js", size: sizeOf(["site.js", "table.js", "catalog.js", "screens-en.js"]) },
          { file: "sites.js", size: sizeOf(["sites.js", "table.js", "sites.css"]) },
        ],
      },
    ]);
  });

  it("fails the build when a rest or a screen is over budget and names them", () => {
    const context = {
      getModuleInfo: unknown,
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
    // The screen with its words is the largest.
    const site = sizeOf(["site.js", "table.js", "catalog.js", "screens-en.js"]);
    expect(site).toBeGreaterThan(sizeOf(["sites.js", "table.js", "sites.css"]));
    expect(() => run({ rest: rest - 1, screen: site })).toThrow(
      /rest loads at most .* \(web\), of a .* budget.*over budget:\n +[\d.]+ KB {2}the web module's rest$/s,
    );
    expect(() => run({ rest, screen: site - 1 })).toThrow(
      /screens at most .* \(web, site\.js\).*over budget:\n +[\d.]+ KB {2}site\.js, a screen of the web module$/s,
    );
    const log = vi.spyOn(console, "log").mockImplementation(() => {});
    expect(() => run({ rest, screen: site })).not.toThrow();
    expect(log).toHaveBeenCalledWith(
      `a module's rest loads at most ${(rest / 1000).toFixed(1)} KB compressed (web), of a ${(rest / 1000).toFixed(1)} KB budget, ` +
        `and one of its screens at most ${(site / 1000).toFixed(1)} KB (web, site.js), of ${(site / 1000).toFixed(1)} KB.`,
    );
  });
});

// A screen that shows a file in the code editor, which loads itself and a
// language as it's shown, and a console whose client the module loads as
// it connects; the shell, which opens a dialog of its own lazily.
/** @param {string} path */
const src = (path) => `/ui/src/${path}`;
const edit = src("modules/web/screens/edit.tsx");
const console_ = src("modules/web/console.ts");
const compare = src("modules/web/screens/compare.tsx");
const shell = src("app/shell.tsx");
const editorEntry = src("design/code-editor/index.tsx");
const editor = src("design/code-editor/editor.tsx");
const languages = src("design/code-editor/languages.ts");

/** @type {Bundle} */
const parts = {
  "index.js": chunk("index.js", {
    isEntry: true,
    facadeModuleId: "/ui/index.html",
    moduleIds: ["/ui/index.html", src("main.tsx"), shell],
  }),
  "dialog.js": lazy("dialog.js", src("app/dialog.tsx")),
  "web.js": lazy("web.js", src("modules/web/index.ts"), ["index.js"]),
  "edit.js": lazy("edit.js", edit, ["index.js", "code-editor.js"], {
    moduleIds: [edit, console_],
  }),
  "compare.js": lazy("compare.js", compare, ["index.js"]),
  "spice.js": lazy("spice.js", "/ui/node_modules/spice/index.js"),
  "code-editor.js": chunk("code-editor.js", { moduleIds: [editorEntry] }),
  "editor.js": lazy("editor.js", editor, ["index.js", "codemirror.js"], {
    moduleIds: [editor, languages],
  }),
  "codemirror.js": chunk("codemirror.js", { moduleIds: ["/ui/node_modules/codemirror/index.js"] }),
  "yaml.js": lazy("yaml.js", "/ui/node_modules/lang-yaml/index.js"),
  "editor-en.js": lazy("editor-en.js", src("design/code-editor/messages/en.json")),
  "editor-de.js": lazy("editor-de.js", src("design/code-editor/messages/de.json")),
  "pseudo.js": lazy("pseudo.js", src("lib/pseudo.ts")),
};

/** @type {Record<string, Partial<ModuleInfo>>} */
const partsGraph = {
  [src("main.tsx")]: {
    importedIds: [shell],
    dynamicallyImportedIds: [src("modules/web/index.ts")],
  },
  [shell]: { dynamicallyImportedIds: [src("app/dialog.tsx")] },
  [edit]: { importedIds: [console_, editorEntry, shell], dynamicallyImportedIds: [compare] },
  [console_]: { dynamicallyImportedIds: ["/ui/node_modules/spice/index.js"] },
  [editorEntry]: {
    dynamicallyImportedIds: [
      editor,
      src("design/code-editor/messages/en.json"),
      src("design/code-editor/messages/de.json"),
      src("lib/pseudo.ts"),
    ],
  },
  [editor]: { importedIds: ["/ui/node_modules/codemirror/index.js", languages] },
  [languages]: { dynamicallyImportedIds: ["/ui/node_modules/lang-yaml/index.js"] },
};

/** @param {string} id @returns {ModuleInfo | null} */
const partsInfo = (id) => {
  const info = partsGraph[id];
  return info ? { importedIds: [], dynamicallyImportedIds: [], ...info } : null;
};

const partsAtStart = [/\/src\/modules\/[^/]+\/index\.tsx?$/];

describe("what a module's screen may load lazily", () => {
  const graph = moduleGraph(parts, partsInfo);
  const loaded = new Set(firstLoad(parts, partsAtStart));

  it("counts the shared parts its code loads and the libraries it loads itself", () => {
    expect([...lazyParts(parts, "edit.js", graph, loaded)].sort()).toEqual([
      // The code editor, with its English words.
      "editor-en.js",
      "editor.js",
      // The console's client.
      "spice.js",
    ]);
  });

  it("leaves out its own lazy chunks, the shell's lazy loads, the languages shared code picks among, and other languages' words", () => {
    const counted = lazyParts(parts, "edit.js", graph, loaded);
    for (const file of ["compare.js", "dialog.js", "yaml.js", "editor-de.js", "pseudo.js"]) {
      expect(counted).not.toContain(file);
    }
  });

  it("counts nothing the shell already loaded the code for", () => {
    const shellHasTheEditor = new Set([...loaded, "code-editor.js"]);
    expect([...lazyParts(parts, "edit.js", graph, shellHasTheEditor)]).toEqual(["spice.js"]);
  });

  it("adds them to the screen's size, with what they import, and keeps its own lazy chunk apart", () => {
    expect(moduleSizes(parts, partsAtStart, partsInfo)).toEqual([
      {
        module: "web",
        rest: 0,
        screens: [
          { file: "compare.js", size: sizeIn(parts, ["compare.js"]) },
          {
            file: "edit.js",
            size: sizeIn(parts, [
              "edit.js",
              "code-editor.js",
              "editor.js",
              "codemirror.js",
              "editor-en.js",
              "spice.js",
            ]),
          },
        ],
      },
    ]);
  });

  it("reads the module graph from the build", () => {
    const context = {
      getModuleInfo: partsInfo,
      /** @param {string} message */
      error: (message) => {
        throw new Error(message);
      },
    };
    const editSize = sizeIn(parts, [
      "edit.js",
      "code-editor.js",
      "editor.js",
      "codemirror.js",
      "editor-en.js",
      "spice.js",
    ]);
    const run = (/** @type {number} */ screen) =>
      /** @type {Function} */ (
        moduleBudgets({ rest: 20_000, screen, atStart: partsAtStart }).writeBundle
      ).call(context, {}, parts);
    expect(() => run(editSize - 1)).toThrow(/edit\.js, a screen of the web module$/);
    vi.spyOn(console, "log").mockImplementation(() => {});
    expect(() => run(editSize)).not.toThrow();
  });
});
