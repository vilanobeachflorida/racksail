// @vitest-environment node
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it, vi } from "vitest";
import { requiredModules } from "../vite.config";
import { bundleBudget, compressedSize, firstLoad } from "./bundle-budget.mjs";
import { trackedFiles } from "./tracked.mjs";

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

/** @type {import("./bundle-budget.mjs").Bundle} */
const bundle = {
  "index.js": chunk("index.js", {
    isEntry: true,
    facadeModuleId: "/ui/index.html",
    imports: ["shared.js"],
    viteMetadata: { importedCss: new Set(["index.css"]) },
  }),
  "shared.js": chunk("shared.js"),
  "index.css": { type: "asset", fileName: "index.css", source: ".a{color:var(--rs-text)}" },
  "web.js": chunk("web.js", {
    isDynamicEntry: true,
    facadeModuleId: "/ui/src/modules/web/index.ts",
    imports: ["globe.js", "shared.js"],
  }),
  "globe.js": chunk("globe.js"),
  "en.js": chunk("en.js", {
    isDynamicEntry: true,
    facadeModuleId: "C:\\ui\\src\\modules\\web\\messages\\en.json",
  }),
  "de.js": chunk("de.js", {
    isDynamicEntry: true,
    facadeModuleId: "/ui/src/modules/web/messages/de.json",
  }),
  "sites.js": chunk("sites.js", {
    isDynamicEntry: true,
    facadeModuleId: "/ui/src/modules/web/screens/sites.tsx",
    imports: ["table.js"],
    viteMetadata: { importedCss: new Set(["sites.css"]) },
  }),
  "table.js": chunk("table.js"),
  "sites.css": { type: "asset", fileName: "sites.css", source: ".b{}" },
  // A chunk the build put several lazily loaded modules in has no facade.
  "entries.js": chunk("entries.js", {
    moduleIds: [
      "/ui/src/modules/dns/index.ts",
      "/ui/src/modules/mail/index.ts",
      "/ui/icons/mail.js",
    ],
    imports: ["shared.js"],
  }),
  "inbox.js": chunk("inbox.js", {
    isDynamicEntry: true,
    facadeModuleId: "/ui/src/app/screens/inbox/card.tsx",
    imports: ["kinds.js"],
  }),
  "kinds.js": chunk("kinds.js"),
  "sign-in.js": chunk("sign-in.js", {
    isDynamicEntry: true,
    facadeModuleId: "/ui/src/app/identity/sign-in.tsx",
    imports: ["shared.js", "form.js"],
  }),
  "form.js": chunk("form.js"),
  "inter.woff2": { type: "asset", fileName: "inter.woff2", source: new Uint8Array(100) },
};

const atStart = [
  /\/src\/modules\/[^/]+\/index\.tsx?$/,
  /\/src\/modules\/[^/]+\/messages\/en\.json$/,
];
const firstScreen = [/\/src\/app\/screens\/inbox\/card\.tsx$/];
const signIn = [/\/src\/app\/identity\/sign-in\.tsx$/];

describe("the bundle budget", () => {
  it("counts the entry, what it imports and what the shell loads before it renders", () => {
    expect(firstLoad(bundle, atStart)).toEqual([
      "en.js",
      "entries.js",
      "globe.js",
      "index.css",
      "index.js",
      "shared.js",
      "web.js",
    ]);
  });

  it("counts what the home screen loads as it shows on top", () => {
    expect(firstLoad(bundle, [...atStart, ...firstScreen])).toEqual([
      "en.js",
      "entries.js",
      "globe.js",
      "inbox.js",
      "index.css",
      "index.js",
      "kinds.js",
      "shared.js",
      "web.js",
    ]);
  });

  it("fails the build over budget and names the largest files", () => {
    const plugin = bundleBudget({ budget: 100, atStart, firstScreen });
    const context = {
      /** @param {string} message */
      error: (message) => {
        throw new Error(message);
      },
    };
    const writeBundle = /** @type {Function} */ (plugin.writeBundle);
    expect(() => writeBundle.call(context, {}, bundle)).toThrow(
      /first screen loads .* KB compressed, of a 0\.1 KB budget: .* for the shell and .* for the home screen\. Load more of it lazily.*\n.*index\.js/s,
    );
    const log = vi.spyOn(console, "log").mockImplementation(() => {});
    const roomy = bundleBudget({ budget: 250_000, atStart, firstScreen });
    expect(() =>
      /** @type {Function} */ (roomy.writeBundle).call(context, {}, bundle),
    ).not.toThrow();
    const home = ["inbox.js", "kinds.js"].reduce((sum, file) => {
      const item = /** @type {import("./bundle-budget.mjs").Chunk} */ (bundle[file]);
      return sum + compressedSize(item.code);
    }, 0);
    expect(log).toHaveBeenCalledWith(
      expect.stringMatching(
        new RegExp(
          `of a 250\\.0 KB budget: .* for the shell and ${(home / 1000).toFixed(1)} KB for the home screen\\.$`,
        ),
      ),
    );
    expect(compressedSize("a".repeat(1000))).toBeLessThan(100);
  });

  it("holds the sign-in page to it too, which loads neither the modules nor the home screen", () => {
    const files = ["form.js", "index.css", "index.js", "shared.js", "sign-in.js"];
    expect(firstLoad(bundle, signIn)).toEqual(files);
    const size = files.reduce((sum, file) => {
      const item =
        /** @type {import("./bundle-budget.mjs").Chunk | import("./bundle-budget.mjs").Asset} */ (
          bundle[file]
        );
      return sum + compressedSize(item.type === "chunk" ? item.code : item.source);
    }, 0);
    const context = {
      /** @param {string} message */
      error: (message) => {
        throw new Error(message);
      },
    };
    const log = vi.spyOn(console, "log").mockImplementation(() => {});
    /** @param {number} budget */
    const build = (budget) => {
      const plugin = bundleBudget({ budget, atStart: [], signIn });
      /** @type {Function} */ (plugin.writeBundle).call(context, {}, bundle);
    };
    build(size);
    expect(log).toHaveBeenLastCalledWith(
      `the sign-in page loads ${(size / 1000).toFixed(1)} KB compressed, of a ${(size / 1000).toFixed(1)} KB budget.`,
    );
    expect(() => build(size - 1)).toThrow(/^the sign-in page loads .*\n.*index\.js/s);
  });
});

describe("the panel's first screen", () => {
  it("counts what each module whose manifest says it's required shows", () => {
    const modules = join(import.meta.dirname, "..", "..", "modules");
    const required = trackedFiles(modules)
      .filter((file) => /^[^/]+\/manifest\.yaml$/.test(file))
      .filter((file) => /^required: true$/m.test(readFileSync(join(modules, file), "utf8")))
      .map((file) => file.slice(0, file.indexOf("/")));
    expect(required).toContain("network");
    expect([...requiredModules].sort()).toEqual(required);
  });
});
