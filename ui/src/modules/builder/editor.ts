import type { Schemas } from "@/lib/api/client";

export type Offer = Schemas["RuntimeOffer"];
export type RuntimeVersion = Schemas["RuntimeVersion"];
export type RuntimeOption = Schemas["RuntimeOption"];
export type RecipeSpec = Schemas["BuilderRecipeSpec"];
export type Runtime = RecipeSpec["runtime"];

export const runtimes: readonly Runtime[] = ["php", "node", "python", "ruby"];

/** What the build form holds: a recipe's build settings, being edited. */
export interface Draft {
  runtime: Runtime;
  version: string;
  /** Extensions by name, with their PECL release, empty for those PHP comes with. */
  extensions: Record<string, string>;
  flags: string[];
  /** php.ini defaults as rows, so a key can be typed before its value. */
  ini: { key: string; value: string }[];
}

/**
 * Whether a recipe's version names a line, such as 8.4, or 24 for Node.js,
 * which follows its newest release.
 */
export const isLine = (version: string) => /^[0-9]+(\.[0-9]+)?$/.test(version);

/** The newest release of each line of a runtime the builder offers, newest first. */
export function versionsOf(offers: readonly Offer[], runtime: Runtime): RuntimeVersion[] {
  const all = offers.find((o) => o.runtime === runtime)?.versions ?? [];
  // Older releases stay buildable for the recipes pinned to them, but
  // new choices are among each line's newest.
  const latest = all.some((v) => v.latest) ? all.filter((v) => v.latest) : all;
  return [...latest].reverse();
}

/** The release a recipe's version stands for: itself, or a line's newest. */
export function versionOf(
  offers: readonly Offer[],
  runtime: Runtime,
  version: string,
): RuntimeVersion | undefined {
  const all = offers.find((o) => o.runtime === runtime)?.versions ?? [];
  if (isLine(version)) {
    // Recipes for Node.js may name a line with its minor version, too.
    const line = all.filter((v) => v.line === version || v.version.startsWith(`${version}.`));
    return line.find((v) => v.latest) ?? line[line.length - 1];
  }
  return all.find((v) => v.version === version);
}

/** A new draft: the newest line that upstream still fixes, following its releases. */
export function newDraft(offers: readonly Offer[], runtime: Runtime = "php"): Draft {
  const versions = versionsOf(offers, runtime);
  const version = versions.find((v) => !v.endOfLife) ?? versions[0];
  return { runtime, version: version?.line ?? "", extensions: {}, flags: [], ini: [] };
}

/** A draft that follows its line's new releases, or stays on the release it has now. */
export function followLine(draft: Draft, offers: readonly Offer[], follow: boolean): Draft {
  const v = versionOf(offers, draft.runtime, draft.version);
  if (!v) {
    return draft;
  }
  return { ...draft, version: follow ? v.line : v.version };
}

/** The draft of a recipe's settings. */
export function draftOf(spec: RecipeSpec): Draft {
  const extensions: Record<string, string> = {};
  for (const e of spec.extensions ?? []) {
    extensions[e.name] = e.version ?? "";
  }
  return {
    runtime: spec.runtime,
    version: spec.version,
    extensions,
    flags: [...(spec.flags ?? [])],
    ini: Object.entries(spec.ini ?? {})
      .sort(([a], [b]) => a.localeCompare(b))
      .map(([key, value]) => ({ key, value })),
  };
}

/**
 * Turns an extension on or off. Turning one on brings the extensions it
 * needs along, with their default releases; one that can't be built for
 * the version stays off.
 */
export function toggleExtension(
  draft: Draft,
  version: RuntimeVersion,
  name: string,
  on: boolean,
): Draft {
  const extensions = { ...draft.extensions };
  if (!on) {
    delete extensions[name];
    return { ...draft, extensions };
  }
  const add = (n: string, seen: Set<string>) => {
    const option = version.extensions?.find((o) => o.name === n);
    if (!option?.available || seen.has(n)) {
      return;
    }
    seen.add(n);
    extensions[n] = extensions[n] ?? option.versions?.[0] ?? "";
    for (const req of option.requires ?? []) {
      add(req, seen);
    }
  };
  add(name, new Set());
  return { ...draft, extensions };
}

/**
 * Moves a draft to another version: extensions and options that version
 * can't build go, and PECL releases it doesn't have become its default.
 * What was dropped is returned, so the form can say so.
 */
export function changeVersion(
  draft: Draft,
  offers: readonly Offer[],
  version: string,
): { draft: Draft; dropped: string[] } {
  const v = versionOf(offers, draft.runtime, version);
  if (!v) {
    return { draft: { ...draft, version }, dropped: [] };
  }
  // A draft that follows its line follows the new one.
  const next = isLine(draft.version) ? v.line : v.version;
  const extensions: Record<string, string> = {};
  const dropped: string[] = [];
  for (const [name, release] of Object.entries(draft.extensions)) {
    const option = v.extensions?.find((o) => o.name === name);
    if (!option?.available) {
      dropped.push(name);
      continue;
    }
    const releases = option.versions ?? [];
    extensions[name] =
      releases.length === 0 ? "" : releases.includes(release) ? release : (releases[0] ?? "");
  }
  const flags = draft.flags.filter((f) => {
    const ok = v.flags?.some((o) => o.name === f && o.available) ?? false;
    if (!ok) {
      dropped.push(f);
    }
    return ok;
  });
  return { draft: { ...draft, version: next, extensions, flags }, dropped };
}

/** Moves a draft to another runtime, at its newest maintained version. */
export function changeRuntime(offers: readonly Offer[], runtime: Runtime): Draft {
  return newDraft(offers, runtime);
}

/** The settings a draft stands for, keeping what the form doesn't edit. */
export function specOf(draft: Draft, base?: RecipeSpec): RecipeSpec {
  const spec: RecipeSpec = { ...(base ?? {}), runtime: draft.runtime, version: draft.version };
  const extensions = Object.entries(draft.extensions)
    .sort(([a], [b]) => a.localeCompare(b))
    .map(([name, version]) => (version ? { name, version } : { name }));
  spec.extensions = draft.runtime === "php" && extensions.length > 0 ? extensions : null;
  spec.flags = draft.flags.length > 0 ? [...draft.flags].sort() : null;
  const ini: Record<string, string> = {};
  for (const row of draft.ini) {
    if (row.key.trim() !== "") {
      ini[row.key.trim()] = row.value;
    }
  }
  if (draft.runtime === "php" && Object.keys(ini).length > 0) {
    spec.ini = ini;
  } else {
    delete spec.ini;
  }
  return spec;
}

/** Whether two specs build the same, by what the hash covers. */
export function sameBuild(a: RecipeSpec, b: RecipeSpec): boolean {
  const key = (s: RecipeSpec) =>
    JSON.stringify([
      s.runtime,
      s.version,
      (s.extensions ?? []).map((e) => `${e.name}@${e.version ?? ""}`).sort(),
      [...(s.flags ?? [])].sort(),
      Object.entries(s.ini ?? {}).sort(([x], [y]) => x.localeCompare(y)),
    ]);
  return key(a) === key(b);
}

/** The PHP extensions a version offers, grouped into those it comes with and PECL's. */
export function groupExtensions(version: RuntimeVersion | undefined): {
  bundled: RuntimeOption[];
  pecl: RuntimeOption[];
} {
  const all = version?.extensions ?? [];
  return {
    bundled: all.filter((o) => (o.versions ?? []).length === 0),
    pecl: all.filter((o) => (o.versions ?? []).length > 0),
  };
}

/** A short hash, as directories name builds. */
export const shortHash = (hash: string | undefined) => (hash ?? "").slice(0, 12);
