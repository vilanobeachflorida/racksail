/**
 * Manifests: their shape, and the checks the panel makes when it installs
 * an add-on, so a mistake shows up in the add-on's own tests; and hook
 * points matched as the panel matches them.
 */
import type { HookLevel, JSONObject } from "./protocol.ts";
import { isObject } from "./protocol.ts";

/** The hook API versions this SDK speaks, newest first. */
export const apiVersions = ["v1"] as const;

/** The hook levels, in the order manifests list them. */
export const levels: readonly HookLevel[] = ["observe", "validate", "modify", "system"];

/** The names manifests use under provides. */
export const capabilities = [
  "dns", "registrar", "backup-target", "notifier", "ai", "billing", "importer", "failover-ip", "auth-provider", "mfa",
] as const;

/** A capability an add-on provides. */
export type Capability = (typeof capabilities)[number];

/** A hook a manifest declares: the point, where * stands for any part of a segment, and the level. */
export interface HookDecl {
  point: string;
  kind: HookLevel;
  /** Orders hooks at one point; lower runs first. */
  priority?: number;
  /** How long the panel waits, such as 500ms or 5s, ten seconds at most. */
  deadline?: string;
  /** What the panel does when the hook fails: block the change, or allow it. */
  failureMode?: "allow" | "block";
  /** Marks a hook that guards security, which the panel won't let fail open. */
  security?: boolean;
}

/** What an add-on may read or write of a kind: all of it, or the fields, labels, deleting and actions named. */
export interface DataScope {
  kind: string;
  fields?: string[];
  labels?: boolean;
  delete?: boolean;
  actions?: string[];
}

/** What the add-on's service may use. */
export interface Limits {
  /** A share of one CPU, such as 10%. */
  cpu?: string;
  memoryMB?: number;
}

/** What an admin approves when installing the add-on. */
export interface Permissions {
  hooks?: HookLevel[];
  read?: DataScope[];
  write?: DataScope[];
  secrets?: boolean;
  /** The hosts, addresses and networks the add-on may reach. */
  network?: string[];
  resources?: Limits;
  override?: boolean;
}

/** Where the add-on's screens show in the panel. */
export interface UIEntry {
  type: "nav" | "tab" | "card" | "command" | "settings" | "column";
  label: string;
  icon?: string;
  /** The kind whose screens a tab or a column goes on. */
  kind?: string;
  /** The path of the screen, or of the GET route that answers a column's values. */
  path?: string;
}

/** An API route of the add-on, served under /api/v1/addons/<id>/. */
export interface RouteDecl {
  method: "GET" | "POST" | "PUT" | "PATCH" | "DELETE";
  path: string;
  /** What the route does, for the panel's API documentation. */
  summary: string;
}

/** An action of a kind the add-on adds. */
export interface ActionDecl {
  name: string;
  title?: string;
  summary: string;
  description?: string;
  risk: "low" | "medium" | "high" | "critical";
  destructive?: boolean;
  reversible?: boolean;
  /** A JSON Schema of the action's input. */
  input?: JSONObject;
}

/** A kind of resource the add-on adds. */
export interface KindDecl {
  /** <namespace>.<name>, in lowercase; an add-on's kinds share the namespace. */
  name: string;
  /** What the IDs of its resources start with. */
  prefix: string;
  scope: "server" | "reseller" | "account";
  title: string;
  plural: string;
  description: string;
  /** A JSON Schema of the resources' settings. */
  schema: JSONObject;
  /** A JSON Schema of the status apply returns. */
  status?: JSONObject;
  /**
   * The settings that hold secrets, such as a token or a webhook's address,
   * as dotted paths of string properties of the schema. The panel keeps
   * their values as the resource's secrets, so the settings the add-on gets
   * hold a reference to each, which it reads with panel.secret. That takes
   * permissions.secrets.
   */
  secrets?: string[];
  actions?: ActionDecl[];
}

/** A manifest, addon.yaml, as an add-on starts from it. */
export interface ManifestInput {
  format?: 1;
  id: string;
  name: string;
  version: string;
  license: string;
  /** The URL of the add-on's source. */
  source: string;
  author: string;
  description: string;
  apiVersions?: string[];
  hooks?: HookDecl[];
  provides?: Capability[];
  permissions: Permissions;
  ui?: UIEntry[];
  routes?: RouteDecl[];
  kinds?: KindDecl[];
}

/** A manifest with what the add-on registered. */
export interface Manifest extends ManifestInput {
  format: 1;
  apiVersions: string[];
}

const idPattern = /^[a-z0-9][a-z0-9-]{1,62}$/;
const versionPattern = /^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$/;
const apiVersionPattern = /^v[0-9]+$/;
const pointPattern = /^[a-z][a-z0-9-]*(\.[a-z0-9*][a-z0-9_*-]*)+$/;
const deadlinePattern = /^([1-9][0-9]{0,3}ms|([1-9]|10)s)$/;
const routePattern = /^\/[A-Za-z0-9/{}._-]*$/;
const kindNamePattern = /^[a-z][a-z0-9]*\.[a-z][a-z0-9_]*$/;
const prefixPattern = /^[a-z]{1,16}$/;
const pluralPattern = /^[a-z][a-z0-9-]*$/;
const actionPattern = /^[a-z][a-z0-9_]*$/;
const cpuPattern = /^[0-9]{1,3}%$/;

// The names the panel keeps for itself, which no add-on's kinds may take.
const reserved = new Set([
  "core", "settings", "jobs", "changes", "events", "search", "resources", "addons", "users", "accounts", "roles",
  "audit", "health", "version", "operations", "kinds", "changesets", "stream", "metrics", "inbox",
  "notifications", "catalog", "hooks", "rules", "modules", "auth", "me", "session", "themes",
]);

/** The fields addon.schema.json allows at the top of a manifest, in the order manifests list them. */
export const topFields = ["format", "id", "name", "version", "license", "source", "author", "description",
  "apiVersions", "hooks", "provides", "permissions", "ui", "routes", "kinds"] as const;

/** The fields addon.schema.json allows under permissions, in the order manifests list them. */
export const permissionFields = ["hooks", "read", "write", "secrets", "network", "resources", "override"] as const;

const hookFields = ["point", "kind", "priority", "deadline", "failureMode", "security"];
const scopeFields = ["kind", "fields", "labels", "delete", "actions"];
const resourceFields = ["cpu", "memoryMB"];
const uiFields = ["type", "label", "icon", "kind", "path"];
const routeFields = ["method", "path", "summary"];
const kindFields = ["name", "prefix", "scope", "title", "plural", "description", "schema", "status", "secrets", "actions"];
const secretPathPattern = /^[a-z][a-zA-Z0-9]*(\.[a-z][a-zA-Z0-9]*)*$/;

/** Returns the schema of the property at a dotted path of a JSON Schema, through the properties of objects. */
function schemaProperty(schema: unknown, path: string): Doc | undefined {
  let at: unknown = schema;
  for (const name of path.split(".")) {
    if (!isObject(at) || !isObject(at["properties"])) return undefined;
    at = at["properties"][name];
  }
  return isObject(at) ? at : undefined;
}
const actionFields = ["name", "title", "summary", "description", "risk", "destructive", "reversible", "input"];
const uiTypes = ["nav", "tab", "card", "command", "settings", "column"];
const methods = ["GET", "POST", "PUT", "PATCH", "DELETE"];

type Doc = { [key: string]: unknown };

const q = (v: unknown) => JSON.stringify(v === undefined ? "" : v);
const isStrings = (v: unknown): v is string[] => Array.isArray(v) && v.every((x) => typeof x === "string");
const isWhole = (v: unknown): v is number => typeof v === "number" && Number.isInteger(v);
const text = (v: unknown) => (typeof v === "string" ? v : "");
const has = (d: Doc, key: string) => Object.hasOwn(d, key);

function segment(pattern: string): RegExp {
  return new RegExp("^" + [...pattern].map((c) => (c === "*" ? "[^.]*" : c.replace(/[\\^$.|?+()[\]{}-]/g, "\\$&"))).join("") + "$");
}

/**
 * Reports whether a point, as a call names it, is one a declared point
 * covers: segment by segment, where * stands for any part of a segment, so
 * web.site.*.validate covers web.site.deploy.validate.
 */
export function matchPoint(declared: string, point: string): boolean {
  const ds = declared.split(".");
  const ps = point.split(".");
  return ds.length === ps.length && ds.every((d, i) => segment(d).test(ps[i] ?? ""));
}

// Whether some segment matches both a and b, where * stands for any run of
// characters: a walk over both patterns at once.
function segmentsMeet(a: string, b: string): boolean {
  const seen = new Set<string>();
  const pending: [number, number][] = [[0, 0]];
  while (pending.length) {
    const [i, j] = pending.pop() ?? [0, 0];
    const key = `${i},${j}`;
    if (seen.has(key)) continue;
    seen.add(key);
    if (i === a.length && j === b.length) return true;
    if (i < a.length && a[i] === "*") {
      pending.push([i + 1, j]);
      if (j < b.length) pending.push([i, j + 1]);
    }
    if (j < b.length && b[j] === "*") {
      pending.push([i, j + 1]);
      if (i < a.length) pending.push([i + 1, j]);
    }
    if (i < a.length && j < b.length && a[i] !== "*" && b[j] !== "*" && a[i] === b[j]) pending.push([i + 1, j + 1]);
  }
  return false;
}

/** Reports whether two declared points cover a point in common. */
export function overlap(a: string, b: string): boolean {
  const xs = a.split(".");
  const ys = b.split(".");
  return xs.length === ys.length && xs.every((x, i) => segmentsMeet(x, ys[i] ?? ""));
}

const unknownFields = (where: string, d: Doc, known: readonly string[]) =>
  Object.keys(d).filter((k) => !known.includes(k)).map((k) => `${where} has ${k}, which addon.schema.json doesn't know`);

/**
 * Returns the problems the panel would find with a manifest, which it would
 * refuse the add-on for: the fields addon.schema.json requires and their
 * shapes, hooks with the permission for their level and no two of a level
 * covering one point, a hook API version this SDK speaks, and kinds, routes
 * and entries the panel can place.
 */
export function validateManifest(m: unknown): string[] {
  if (!isObject(m)) return ["the manifest isn't a mapping"];
  const problems: string[] = [];
  const bad = (p: string) => problems.push(p);
  for (const k of Object.keys(m)) if (!(topFields as readonly string[]).includes(k)) bad(`the manifest has ${k}, which addon.schema.json doesn't know`);
  if (m["format"] !== 1) bad(`format is ${q(m["format"] ?? null)}; it must be 1`);
  if (typeof m["id"] !== "string" || !idPattern.test(m["id"])) bad(`id ${q(m["id"])} must be 2 to 63 lowercase letters, digits and hyphens`);
  const name = m["name"];
  if (typeof name !== "string" || name.length === 0 || [...name].length > 80) bad("name must be 1 to 80 characters");
  if (typeof m["version"] !== "string" || !versionPattern.test(m["version"])) bad(`version ${q(m["version"])} isn't a semantic version such as 1.0.0`);
  for (const key of ["license", "author", "description"]) if (!text(m[key]).trim()) bad(`${key} is empty`);
  const source = m["source"];
  if (typeof source !== "string" || !(source.startsWith("https://") || source.startsWith("http://"))) {
    bad(`source ${q(source ?? "")} must be the URL of the add-on's source`);
  }
  let versions: string[] = [];
  if (isStrings(m["apiVersions"])) versions = m["apiVersions"];
  else bad("apiVersions must be a list of versions such as v1");
  for (const v of versions) if (!apiVersionPattern.test(v)) bad(`apiVersions has ${q(v)}, which isn't a version such as v1`);
  if (new Set(versions).size !== versions.length) bad("apiVersions names a version twice");
  if (!versions.some((v) => (apiVersions as readonly string[]).includes(v))) {
    bad(`apiVersions ${JSON.stringify(versions)} names no hook API version this SDK speaks (${apiVersions.join(", ")})`);
  }
  let perms: Doc = {};
  if (isObject(m["permissions"])) perms = m["permissions"];
  else bad("the manifest needs permissions, even an empty mapping");
  problems.push(...permissionProblems(perms));
  const granted = isStrings(perms["hooks"]) ? perms["hooks"] : [];
  let hooks: unknown[] = [];
  if (Array.isArray(m["hooks"] ?? [])) hooks = (m["hooks"] ?? []) as unknown[];
  else bad("hooks must be a list");
  for (const h of hooks) problems.push(...hookProblems(h, granted));
  problems.push(...overlapProblems(hooks.filter(isObject)));
  let provides: string[] = [];
  if (isStrings(m["provides"] ?? [])) provides = (m["provides"] ?? []) as string[];
  else bad("provides must be a list of capabilities");
  for (const c of provides) {
    if (!(capabilities as readonly string[]).includes(c)) bad(`provides has ${q(c)}, which isn't one of ${capabilities.join(", ")}`);
  }
  if (new Set(provides).size !== provides.length) bad("provides names a capability twice");
  let routes: unknown[] = [];
  if (Array.isArray(m["routes"] ?? [])) routes = (m["routes"] ?? []) as unknown[];
  else bad("routes must be a list");
  for (const r of routes) problems.push(...routeProblems(r));
  let ui: unknown[] = [];
  if (Array.isArray(m["ui"] ?? [])) ui = (m["ui"] ?? []) as unknown[];
  else bad("ui must be a list");
  for (const e of ui) problems.push(...uiProblems(e, routes.filter(isObject)));
  let kinds: unknown[] = [];
  if (Array.isArray(m["kinds"] ?? [])) kinds = (m["kinds"] ?? []) as unknown[];
  else bad("kinds must be a list");
  problems.push(...kindProblems(kinds, granted, perms["secrets"] === true));
  return problems;
}

function permissionProblems(perms: Doc): string[] {
  const problems = unknownFields("permissions", perms, permissionFields);
  const bad = (p: string) => problems.push(p);
  let hookLevels: string[] = [];
  if (isStrings(perms["hooks"] ?? [])) hookLevels = (perms["hooks"] ?? []) as string[];
  else bad("permissions.hooks must be a list of hook levels");
  for (const lv of hookLevels) {
    if (!(levels as readonly string[]).includes(lv)) bad(`permissions.hooks has ${q(lv)}, which isn't observe, validate, modify or system`);
  }
  if (new Set(hookLevels).size !== hookLevels.length) bad("permissions.hooks names a level twice");
  for (const which of ["read", "write"]) {
    const scopes = perms[which] ?? [];
    if (!Array.isArray(scopes)) {
      bad(`permissions.${which} must be a list of data scopes`);
      continue;
    }
    for (const s of scopes as unknown[]) {
      if (!isObject(s)) {
        bad(`permissions.${which} holds something that isn't a data scope`);
        continue;
      }
      const kind = text(s["kind"]);
      problems.push(...unknownFields(`the scope of ${kind}`, s, scopeFields));
      if (!kind.trim()) bad("a data scope names no kind");
      if (has(s, "fields") && !isStrings(s["fields"])) bad(`the scope of ${kind} has fields that aren't a list of field names`);
      for (const flag of ["labels", "delete"]) {
        if (has(s, flag) && typeof s[flag] !== "boolean") bad(`the scope of ${kind} has ${flag} ${q(s[flag])}; it must be true or false`);
      }
      let actions: string[] = [];
      if (isStrings(s["actions"] ?? [])) actions = (s["actions"] ?? []) as string[];
      else bad(`the scope of ${kind} has actions that aren't a list of action names`);
      for (const a of actions) if (!actionPattern.test(a)) bad(`the scope of ${kind} names the action ${q(a)}, which isn't an action's name`);
      if (which === "read" && (s["delete"] === true || actions.length)) bad(`reading ${kind} can't delete or run actions; that takes permissions.write`);
    }
  }
  for (const flag of ["secrets", "override"]) {
    if (has(perms, flag) && typeof perms[flag] !== "boolean") bad(`permissions.${flag} must be true or false`);
  }
  if (has(perms, "network") && !isStrings(perms["network"])) bad("permissions.network must be a list of hosts, addresses or networks");
  const res = perms["resources"];
  if (res !== undefined && res !== null) {
    if (!isObject(res)) bad("permissions.resources must be a mapping");
    else {
      problems.push(...unknownFields("permissions.resources", res, resourceFields));
      const cpu = res["cpu"] ?? "";
      if (cpu !== "" && (typeof cpu !== "string" || !cpuPattern.test(cpu))) bad(`permissions.resources.cpu ${q(cpu)} must be a percentage such as 10%`);
      const mem = res["memoryMB"] ?? 0;
      if (!isWhole(mem) || (mem !== 0 && mem < 16)) bad("permissions.resources.memoryMB must be at least 16");
    }
  }
  return problems;
}

function hookProblems(h: unknown, granted: string[]): string[] {
  if (!isObject(h)) return ["hooks holds something that isn't a hook"];
  const point = h["point"] ?? "";
  const kind = h["kind"] ?? "";
  const where = typeof point === "string" ? point : JSON.stringify(point);
  const problems = unknownFields(`the hook on ${where}`, h, hookFields);
  const bad = (p: string) => problems.push(p);
  if (typeof point !== "string" || !pointPattern.test(point)) bad(`hook point ${q(point)} isn't a point's name`);
  else if (typeof kind !== "string" || !(levels as readonly string[]).includes(kind)) {
    bad(`the hook on ${point} has kind ${q(kind)}, which isn't observe, validate, modify or system`);
  } else if (!granted.includes(kind)) bad(`the ${kind} hook on ${point} needs ${kind} under permissions.hooks`);
  if (has(h, "priority") && !isWhole(h["priority"])) bad(`the hook on ${where} has priority ${q(h["priority"])}; it must be a whole number`);
  const deadline = h["deadline"] ?? "";
  if (deadline !== "" && (typeof deadline !== "string" || !deadlinePattern.test(deadline))) {
    bad(`the hook on ${where} has deadline ${q(deadline)}; it must be like 500ms or 5s, ten seconds at most`);
  }
  const failure = h["failureMode"] ?? "";
  if (failure !== "" && failure !== "allow" && failure !== "block") bad(`the hook on ${where} has failure mode ${q(failure)}; it must be block or allow`);
  if (has(h, "security") && typeof h["security"] !== "boolean") bad(`the hook on ${where} has security ${q(h["security"])}; it must be true or false`);
  if (kind === "system" && typeof point === "string" && point.includes("*")) {
    bad(`the system hook on ${point} names a pattern; system hooks name one service's configuration`);
  }
  return problems;
}

// The panel calls an add-on once for each of its hooks that covers a point,
// and the call doesn't say which hook it is for, so two hooks of one level
// covering the same point would each be answered twice.
function overlapProblems(hooks: Doc[]): string[] {
  const problems: string[] = [];
  hooks.forEach((a, i) => {
    for (const b of hooks.slice(i + 1)) {
      const pa = a["point"];
      const pb = b["point"];
      if (a["kind"] !== b["kind"] || typeof pa !== "string" || typeof pb !== "string" || !overlap(pa, pb)) continue;
      const where = pa === pb ? `on ${pa}` : `on ${pa} and ${pb}`;
      problems.push(`the ${text(a["kind"])} hooks ${where} cover the same points; the panel calls the add-on once for each ` +
        "hook and the call doesn't say which, so declare one hook there and tell the points apart by the call's point");
    }
  });
  return problems;
}

function routeProblems(r: unknown): string[] {
  if (!isObject(r)) return ["routes holds something that isn't a route"];
  const method = r["method"] ?? "";
  const path = r["path"] ?? "";
  const summary = r["summary"] ?? "";
  const where = `the route ${String(method)} ${String(path)}`;
  const problems = unknownFields(where, r, routeFields);
  const bad = (p: string) => problems.push(p);
  if (typeof method !== "string" || !methods.includes(method)) bad(`${where} has a method the panel doesn't pass on`);
  else if (typeof path !== "string" || !routePattern.test(path)) bad(`the route path ${q(path)} must start with / and hold letters, digits, {, }, ., _ and -`);
  else if (typeof summary !== "string" || !summary.trim()) bad(`${where} has no summary`);
  if (typeof path === "string") {
    const first = path.replace(/^\/+|\/+$/g, "").split("/")[0] ?? "";
    if (first === "ui" || first === "frames") bad(`${where} is under /${first}/, where the panel serves the add-on's screens`);
  }
  return problems;
}

function uiProblems(e: unknown, routes: Doc[]): string[] {
  if (!isObject(e)) return ["ui holds something that isn't an entry"];
  const type = e["type"] ?? "";
  const label = e["label"] ?? "";
  const problems = unknownFields(`the entry ${q(label)}`, e, uiFields);
  const bad = (p: string) => problems.push(p);
  if (typeof type !== "string" || !uiTypes.includes(type)) {
    bad(`the entry ${q(label)} has type ${q(type)}, which isn't nav, tab, card, command, settings or column`);
  }
  if (typeof label !== "string" || !label.trim()) bad(`an entry of type ${String(type)} has no label`);
  if ((type === "tab" || type === "column") && !text(e["kind"]).trim()) bad(`the ${type} ${q(label)} needs the kind whose screens it goes on`);
  if (type === "column") {
    const path = text(e["path"]).replace(/^\/+|\/+$/g, "");
    if (!path || !routes.some((r) => r["method"] === "GET" && text(r["path"]).replace(/^\/+|\/+$/g, "") === path)) {
      bad(`the column ${q(label)} needs the path of one of the add-on's GET routes, which answers its values`);
    }
  }
  return problems;
}

function kindProblems(kinds: unknown[], granted: string[], readsSecrets: boolean): string[] {
  if (!kinds.length) return [];
  const problems: string[] = [];
  const bad = (p: string) => problems.push(p);
  if (!granted.includes("system")) bad("adding kinds takes system under permissions.hooks");
  const first = isObject(kinds[0]) ? text(kinds[0]["name"]) : "";
  const ns = first.split(".")[0] ?? "";
  const seen = new Set<string>();
  for (const k of kinds) {
    if (!isObject(k)) {
      bad("kinds holds something that isn't a kind");
      continue;
    }
    const name = k["name"] ?? "";
    const named = text(name);
    problems.push(...unknownFields(`the kind ${named}`, k, kindFields));
    const kns = named.split(".")[0] ?? "";
    if (typeof name !== "string" || !kindNamePattern.test(name)) bad(`the kind ${q(name)} isn't named <namespace>.<name> in lowercase`);
    else if (kns !== ns) bad(`the kinds ${first} and ${name} don't share the part of their names before the dot`);
    else if (reserved.has(kns)) bad(`the kind ${name} is in ${kns}, which the panel keeps for itself`);
    const prefix = k["prefix"] ?? "";
    const plural = k["plural"] ?? "";
    if (typeof prefix !== "string" || !prefixPattern.test(prefix)) bad(`the kind ${named} has prefix ${q(prefix)}; it must be up to 16 lowercase letters`);
    if (typeof plural !== "string" || !pluralPattern.test(plural)) bad(`the kind ${named} has plural ${q(plural)}; it must be lowercase words joined by hyphens`);
    if (!["server", "reseller", "account"].includes(text(k["scope"]))) bad(`the kind ${named} has scope ${q(k["scope"])}; it must be server, reseller or account`);
    if (!text(k["title"]).trim() || !text(k["description"]).trim()) bad(`the kind ${named} needs a title and a description`);
    if (!isObject(k["schema"])) bad(`the kind ${named} has no schema`);
    if (has(k, "status") && !isObject(k["status"])) bad(`the kind ${named} has a status that isn't a JSON Schema`);
    for (const key of [`name:${named}`, `prefix:${String(prefix)}`, `plural:${String(plural)}`]) {
      if (seen.has(key)) bad(`the kind ${named} has a name, prefix or plural another of the add-on's kinds has`);
      seen.add(key);
    }
    const secrets = k["secrets"] ?? [];
    if (!isStrings(secrets)) bad(`the secrets of ${named} must be a list of fields`);
    else {
      if (secrets.length && !readsSecrets) bad(`the kind ${named} keeps secrets, which the add-on reads with secrets under permissions`);
      const listed = new Set<string>();
      for (const path of secrets) {
        const prop = schemaProperty(k["schema"], path);
        if (path.length > 48 || !secretPathPattern.test(path)) bad(`the secret field ${q(path)} of ${named} must be camelCase names joined by dots, at most 48 characters`);
        else if (listed.has(path)) bad(`the kind ${named} names the secret field ${path} twice`);
        else if (!prop) bad(`the secret field ${path} isn't a property of the schema of ${named}`);
        else if (prop["type"] !== "string") bad(`the secret field ${path} of ${named} must have type string, as its value is kept as text`);
        listed.add(path);
      }
    }
    const actions = k["actions"] ?? [];
    if (!Array.isArray(actions)) {
      bad(`the actions of ${named} must be a list`);
      continue;
    }
    for (const a of actions as unknown[]) {
      if (!isObject(a)) {
        bad(`the actions of ${named} hold something that isn't an action`);
        continue;
      }
      const action = a["name"] ?? "";
      problems.push(...unknownFields(`the action ${text(action)} of ${named}`, a, actionFields));
      if (typeof action !== "string" || !actionPattern.test(action) || !text(a["summary"]).trim()) {
        bad(`the action ${q(action)} of ${named} needs a lowercase name and a summary`);
      }
      if (!["low", "medium", "high", "critical"].includes(text(a["risk"]))) {
        bad(`the action ${text(action)} of ${named} needs a risk of low, medium, high or critical`);
      }
    }
  }
  return problems;
}
