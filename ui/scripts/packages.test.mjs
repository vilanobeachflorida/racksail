// @vitest-environment node
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { expect, it } from "vitest";
import { trackedFiles } from "./tracked.mjs";

const ui = join(import.meta.dirname, "..");

/** @param {string} file */
function json(file) {
  return JSON.parse(readFileSync(join(ui, file), "utf8"));
}

/** @param {string} text */
function literal(text) {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/** @param {string} name */
function installed(name) {
  return json(join("node_modules", name, "package.json"));
}

/**
 * The commands a package installs, which the UI's scripts run by name.
 * @param {string} name
 */
function commands(name) {
  const { bin } = installed(name);
  if (typeof bin === "string") {
    return [name.replace(/^@[^/]+\//, "")];
  }
  return Object.keys(bin ?? {});
}

/**
 * The peers a package can't work without, which the UI installs for it.
 * @param {string} name
 */
function peers(name) {
  const { peerDependencies = {}, peerDependenciesMeta = {} } = installed(name);
  return Object.keys(peerDependencies).filter((peer) => !peerDependenciesMeta[peer]?.optional);
}

// A package the UI installs and nothing uses still costs every install,
// every audit and every update; the end-to-end suites install the browser
// tests' packages themselves.
it("installs only the packages it uses", () => {
  const pkg = json("package.json");
  const names = [...Object.keys(pkg.dependencies), ...Object.keys(pkg.devDependencies)];
  const files = trackedFiles(ui).filter((file) => file !== "scripts/packages.test.mjs");
  const sources = files
    .filter((file) => /\.(?:[cm]?[jt]sx?|css|html)$/.test(file))
    .map((file) => readFileSync(join(ui, file), "utf8"));
  const scripts = Object.values(pkg.scripts);
  // A package of types counts when the package it types does, or when a
  // tsconfig asks for its types, as for Node's.
  const types = files
    .filter((file) => /^tsconfig.*\.json$/.test(file))
    .flatMap(
      (file) => readFileSync(join(ui, file), "utf8").match(/"types"\s*:\s*\[[^\]]*\]/g) ?? [],
    )
    .flatMap((list) => [...list.matchAll(/"([^"]+)"/g)].map((m) => m[1]))
    .filter((type) => type !== "types");

  /** @param {string} name */
  const imported = (name) => {
    const named = new RegExp(`["']${literal(name)}["'/]`);
    return sources.some((source) => named.test(source));
  };
  /** @param {string} name */
  const run = (name) =>
    commands(name).some((command) => {
      const ran = new RegExp(`(?:^|[\\s&;|(])${literal(command)}(?:\\s|$)`);
      return scripts.some((script) => ran.test(script));
    });
  /** @param {string} name */
  const typed = (name) => {
    const of = name.replace(/^@types\//, "").replace(/^([^_]+)__(.+)$/, "@$1/$2");
    return name.startsWith("@types/") && (types.includes(of) || imported(of));
  };

  const used = new Set(names.filter((name) => imported(name) || run(name) || typed(name)));
  for (let grew = true; grew; ) {
    grew = false;
    for (const peer of [...used].flatMap(peers)) {
      if (names.includes(peer) && !used.has(peer)) {
        used.add(peer);
        grew = true;
      }
    }
  }
  expect(
    names.filter((name) => !used.has(name)),
    "packages neither imported, run by a script, typed nor needed as a peer",
  ).toEqual([]);
  // The check finds the uses that aren't imports: commands, tsconfig types
  // and peers.
  for (const name of ["typescript", "@types/node", "@testing-library/dom"]) {
    expect(used, name).toContain(name);
  }
});
