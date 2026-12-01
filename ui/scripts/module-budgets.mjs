// Holds each module to its budgets (docs/architecture/conventions.md), the
// way bundle-budget.mjs holds the first screen to its own: what turning a
// module on adds to every page, its rest with the English words that load
// with it, and what each of its screens then adds as it opens, with the
// English words it may load as it renders, compressed. What the shell loads
// before it renders, every module's entry file among it, is the first
// screen's and doesn't count again; neither does a module's rest for its
// screens, since it loads first.

import { compressedSize, firstLoad } from "./bundle-budget.mjs";

/**
 * @typedef {import("./bundle-budget.mjs").Bundle} Bundle
 * @typedef {import("./bundle-budget.mjs").Chunk & { dynamicImports?: string[] }} Chunk
 * @typedef {{ rest: string[], words: string[], screens: string[] }} ModuleChunks
 * @typedef {{ module: string, rest: number, screens: { file: string, size: number }[] }} ModuleSizes
 */

/**
 * The files loading a chunk downloads: the chunk, what it imports, and their
 * styles.
 * @param {Bundle} bundle
 * @param {string} file
 * @param {Set<string>} [into]
 * @returns {Set<string>}
 */
export function loads(bundle, file, into = new Set()) {
  const item = bundle[file];
  if (into.has(file) || !item) {
    return into;
  }
  into.add(file);
  if (item.type === "chunk") {
    for (const imported of item.imports) {
      loads(bundle, imported, into);
    }
    for (const css of item.viteMetadata?.importedCss ?? []) {
      loads(bundle, css, into);
    }
  }
  return into;
}

// Where a lazily loaded file of a module is, after src/modules/<id>/.
const inModule = /\/src\/modules\/([^/]+)\/(.+)$/;
// The module's entry file and its messages, which the shell loads; the
// messages of other languages, and of errors, which load with a language.
const notTheModules = /^(?:index\.tsx?|messages\/[^/]+\.json|messages\/errors\/.+)$/;
const restFiles = /^(?:rest\.tsx?|messages\/rest\/en\.json)$/;
// Catalogs of other languages than English, wherever a module keeps them.
const otherLanguage = /(?:^|\/)messages\/(?:.+\/)?(?!en\.json$)[^/]+\.json$/;
// The English catalogs a module's screens load as they render, beside its
// entry's and its rest's, such as its screens' words or a card's.
const words = /(?:^|\/)messages\/(?:.+\/)?en\.json$/;

/**
 * The lazily loaded chunks of each module, by its ID: its rest and the
 * English words that load with it, the English words its screens load as
 * they render, and everything else it loads when it's needed, its screens,
 * cards, tabs and settings pages.
 * @param {Bundle} bundle
 * @returns {Map<string, ModuleChunks>}
 */
export function moduleChunks(bundle) {
  /** @type {Map<string, ModuleChunks>} */
  const modules = new Map();
  for (const item of Object.values(bundle)) {
    if (item.type !== "chunk" || !item.isDynamicEntry || !item.facadeModuleId) {
      continue;
    }
    const match = inModule.exec(item.facadeModuleId.split("\\").join("/"));
    if (!match || notTheModules.test(match[2])) {
      continue;
    }
    const [, id, path] = match;
    const chunks = modules.get(id) ?? { rest: [], words: [], screens: [] };
    modules.set(id, chunks);
    if (restFiles.test(path)) {
      chunks.rest.push(item.fileName);
    } else if (words.test(path)) {
      chunks.words.push(item.fileName);
    } else if (!otherLanguage.test(path)) {
      chunks.screens.push(item.fileName);
    }
  }
  return modules;
}

/**
 * The files a module's screen downloads as it opens and renders: what it
 * loads, and the module's English catalogs that what it loads imports
 * lazily. Which of them it asks for is only known as it runs, so each
 * counts toward every screen that could load it.
 * @param {Bundle} bundle
 * @param {string} file
 * @param {readonly string[]} catalogs the module's English catalogs beside its entry's and its rest's
 * @returns {Set<string>}
 */
export function screenLoads(bundle, file, catalogs) {
  const files = loads(bundle, file);
  for (const loaded of [...files]) {
    const item = bundle[loaded];
    if (item?.type !== "chunk") {
      continue;
    }
    /** @type {Chunk} */
    const chunk = item;
    for (const imported of chunk.dynamicImports ?? []) {
      if (catalogs.includes(imported)) {
        loads(bundle, imported, files);
      }
    }
  }
  return files;
}

/**
 * What each module adds, compressed: its rest beyond what the shell loads,
 * and each of its screens, with the words it loads, beyond the shell and
 * the rest.
 * @param {Bundle} bundle
 * @param {readonly RegExp[]} atStart the modules, by path, that the shell loads lazily before it renders
 * @returns {ModuleSizes[]}
 */
export function moduleSizes(bundle, atStart) {
  const shell = new Set(firstLoad(bundle, atStart));
  /** @param {Iterable<string>} files @param {Set<string>} loaded */
  const added = (files, loaded) => {
    let size = 0;
    for (const file of files) {
      const item = bundle[file];
      if (!loaded.has(file) && item) {
        size += compressedSize(item.type === "chunk" ? item.code : item.source);
      }
    }
    return size;
  };
  return [...moduleChunks(bundle)]
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([module, chunks]) => {
      /** @type {Set<string>} */
      const rest = new Set();
      for (const file of chunks.rest) {
        loads(bundle, file, rest);
      }
      const before = new Set([...shell, ...rest]);
      return {
        module,
        rest: added(rest, shell),
        screens: chunks.screens
          .sort()
          .map((file) => ({ file, size: added(screenLoads(bundle, file, chunks.words), before) })),
      };
    });
}

/** @param {number} bytes */
const kb = (bytes) => `${(bytes / 1000).toFixed(1)} KB`;

/**
 * Fails the build when a module's rest or one of its screens is over
 * budget, and says what the largest weigh.
 * @param {{ rest: number, screen: number, atStart: readonly RegExp[] }} options
 *   rest and screen in bytes; atStart, the modules the shell loads lazily
 *   before it renders, as the first screen's budget has them
 * @returns {import("vite").Plugin}
 */
export function moduleBudgets({ rest, screen, atStart }) {
  return {
    name: "racksail:module-budgets",
    apply: "build",
    /** @param {unknown} _options @param {Bundle} bundle */
    writeBundle(_options, bundle) {
      const sizes = moduleSizes(bundle, atStart);
      if (sizes.length === 0) {
        return;
      }
      const screens = sizes.flatMap(({ module, screens }) =>
        screens.map(({ file, size }) => ({ module, file, size })),
      );
      const largestRest = sizes.reduce((a, b) => (b.rest > a.rest ? b : a));
      const largestScreen = screens.reduce((a, b) => (b.size > a.size ? b : a), {
        module: "",
        file: "",
        size: 0,
      });
      const summary =
        `a module's rest loads at most ${kb(largestRest.rest)} compressed (${largestRest.module}), ` +
        `of a ${kb(rest)} budget, and one of its screens at most ${kb(largestScreen.size)}` +
        (largestScreen.file ? ` (${largestScreen.module}, ${largestScreen.file})` : "") +
        `, of ${kb(screen)}`;
      const over = [
        ...sizes
          .filter((m) => m.rest > rest)
          .map((m) => ({ size: m.rest, what: `the ${m.module} module's rest` })),
        ...screens
          .filter((s) => s.size > screen)
          .map((s) => ({ size: s.size, what: `${s.file}, a screen of the ${s.module} module` })),
      ].sort((a, b) => b.size - a.size);
      if (over.length > 0) {
        const list = over.map(({ size, what }) => `  ${kb(size).padStart(9)}  ${what}`).join("\n");
        this.error(
          `${summary}. Move what isn't needed at once into screens of their own, loaded as they open; over budget:\n${list}`,
        );
      }
      console.log(`${summary}.`);
    },
  };
}
