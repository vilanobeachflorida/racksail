/**
 * A fake panel for an add-on's tests.
 *
 * FakePanel checks the add-on's manifest as the panel does, serves the
 * add-on on a Unix socket and calls it there as the panel does: its health,
 * its hooks with only what its permissions let it read, the capabilities it
 * provides, the plans and applies of its kinds, with the plans' steps
 * carried out in a directory of the test's own, and its routes and screens,
 * whose bodies it sends in chunks as the panel passes them on. It checks the
 * answers as the panel would: a modify hook's answer is taken into the
 * change set by the panel's rules, so what the add-on may not write fails
 * the test and what the panel would ignore is left out.
 *
 * It also serves the API the add-on's panel client calls back, from
 * resources and secrets the test puts there, holding every call to the
 * add-on's permissions as the panel does and answering changes with change
 * sets like the panel's:
 *
 *     const panel = await FakePanel.start(addon);
 *     const { denied, reason } = await panel.validate("web.site.deploy.validate", change);
 *     await panel.close();
 */
import { AssertionError } from "node:assert";
import {
  chmodSync, existsSync, lstatSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, readlinkSync, rmdirSync, rmSync, unlinkSync, writeFileSync,
} from "node:fs";
import { createServer, request as httpRequest, type IncomingHttpHeaders, type IncomingMessage, type Server, type ServerResponse } from "node:http";
import { join } from "node:path";
import { matchRoute, readBody, type Addon } from "./addon.ts";
import { checkSteps } from "./kinds.ts";
import { apiVersions, matchPoint, type Manifest, type Permissions } from "./manifest.ts";
import { Panel, type Resource } from "./panel.ts";
import type {
  Actor, ChangeSet, Contribution, Effect, FieldDiff, Health, JSONObject, JSONValue, KindAction, KindApplied, KindPlan,
  KindResource, Op, Problem, ResourceChange, Risk, Source, Step,
} from "./protocol.ts";
import { isObject, problem } from "./protocol.ts";

/** Who the fake panel says makes the changes it sends hooks, and asks for routes and screens. */
export const actor: Actor = { type: "user", id: "user_test", name: "ada", source: "ui" };

/** The token the fake panel gives the add-on's client. */
export const token = "rsa_test_token";

const risks: readonly Risk[] = ["read", "low", "medium", "high", "critical"];
const ident = /^[A-Za-z_][A-Za-z0-9_-]*$/;

type Doc = { [key: string]: unknown };

/** A problem the add-on answered a call with. */
export class Failure extends Error {
  readonly status: number;
  readonly code: string;
  readonly problem: Problem;
  constructor(status: number, body: unknown) {
    const p = isObject(body) ? body : {};
    const text = (key: string) => (typeof p[key] === "string" ? p[key] : "");
    super(text("detail") || text("title") || `the add-on answered ${status}`);
    this.status = status;
    this.code = text("code") || "addon.failed";
    this.problem = { title: text("title"), status, detail: text("detail"), code: this.code };
  }
}

// A refusal of what the add-on asked for or answered, as the panel words it.
class Refused extends Error {
  readonly status: number;
  readonly code: string;
  constructor(status: number, code: string, detail: string) {
    super(detail);
    this.status = status;
    this.code = code;
  }
}

const fail = (message: string) => new AssertionError({ message });
const clone = <T>(v: T): T => (v === undefined ? v : structuredClone(v));
const absent = (v: unknown) => v === undefined || v === null;

// JSON values as the panel compares them.
function same(a: unknown, b: unknown): boolean {
  if (Array.isArray(a) || Array.isArray(b)) {
    return Array.isArray(a) && Array.isArray(b) && a.length === b.length && a.every((x, i) => same(x, b[i]));
  }
  if (isObject(a) || isObject(b)) {
    if (!isObject(a) || !isObject(b)) return false;
    const ka = Object.keys(a);
    return ka.length === Object.keys(b).length && ka.every((k) => Object.hasOwn(b, k) && same(a[k], b[k]));
  }
  return a === b;
}

function joinPath(path: string, key: string): string {
  if (!ident.test(key)) return `${path}[${JSON.stringify(key)}]`;
  return path ? `${path}.${key}` : key;
}

/**
 * Returns how after differs from before, field by field, as the panel's
 * change sets say it: paths with dots and indexes, such as domains[0], and
 * whether each field was added, removed or replaced.
 */
export function diff(before: unknown, after: unknown): FieldDiff[] {
  let a = clone(before);
  let b = clone(after);
  if (isObject(b) && absent(a)) a = {};
  if (isObject(a) && absent(b)) b = {};
  const out: FieldDiff[] = [];
  diffValue("", a, b, out);
  return out;
}

function diffValue(path: string, a: unknown, b: unknown, out: FieldDiff[]): void {
  if (absent(a) && absent(b)) return;
  if (absent(a)) out.push({ path, op: "add", after: b as JSONValue });
  else if (absent(b)) out.push({ path, op: "remove", before: a as JSONValue });
  else if (isObject(a) && isObject(b)) {
    for (const k of [...new Set([...Object.keys(a), ...Object.keys(b)])].sort()) diffValue(joinPath(path, k), a[k], b[k], out);
  } else if (Array.isArray(a) && Array.isArray(b)) {
    for (let i = 0; i < Math.max(a.length, b.length); i++) diffValue(`${path}[${i}]`, a[i], b[i], out);
  } else if (!same(a, b)) out.push({ path, op: "replace", before: a as JSONValue, after: b as JSONValue });
}

/** Reports whether a diff's path lies within fields; null allows every path. */
export function pathAllowed(path: string, fields: readonly string[] | null): boolean {
  if (fields === null) return true;
  return fields.some((f) => path === f || path.startsWith(f + ".") || path.startsWith(f + "["));
}

/** Returns the fields of a document that fields name, by their dotted paths; null keeps everything. */
export function project<T>(doc: T, fields: readonly string[] | null): T | JSONObject | null {
  if (fields === null || absent(doc)) return clone(doc);
  if (!isObject(doc)) return null;
  const out: JSONObject = {};
  for (const f of fields) {
    const parts = f.split(".");
    let cur: unknown = doc;
    for (const p of parts) cur = isObject(cur) ? cur[p] : undefined;
    if (absent(cur)) continue;
    let dst: JSONObject = out;
    for (const p of parts.slice(0, -1)) {
      const next = dst[p];
      if (isObject(next)) dst = next;
      else dst = dst[p] = {};
    }
    dst[parts[parts.length - 1] ?? ""] = clone(cur) as JSONValue;
  }
  return out;
}

function lookup(doc: unknown, path: string): [unknown, boolean] {
  let cur = doc;
  for (const p of path.split(".")) {
    if (!isObject(cur) || !Object.hasOwn(cur, p)) return [undefined, false];
    cur = cur[p];
  }
  return [cur, true];
}

function writePath(doc: Doc, path: string, value: unknown, present: boolean): void {
  const parts = path.split(".");
  let cur = doc;
  for (const p of parts.slice(0, -1)) {
    const next = cur[p];
    if (isObject(next)) cur = next;
    else {
      if (!present) return;
      cur = cur[p] = {};
    }
  }
  const last = parts[parts.length - 1] ?? "";
  if (present) cur[last] = clone(value);
  else delete cur[last];
}

// Takes the fields an add-on changed from its answer into the full spec,
// each whole, refusing a change outside the fields it may write.
function applyDiffs(full: unknown, returned: unknown, diffs: FieldDiff[], fields: readonly string[] | null): JSONObject {
  const doc: Doc = isObject(full) ? clone(full) : {};
  if (!isObject(returned)) throw new Refused(422, "addons.bad_answer", "the add-on's spec isn't a JSON object");
  const roots: string[] = [];
  for (const d of diffs) {
    const root = fields === null ? (d.path.split(/[.[]/, 1)[0] ?? "") : (fields.find((f) => pathAllowed(d.path, [f])) ?? "");
    if (!root) throw new Refused(403, "addons.field_denied", `the add-on changed ${d.path}, which it may not change`);
    if (!roots.includes(root)) roots.push(root);
  }
  for (const root of roots) {
    const [value, present] = lookup(returned, root);
    writePath(doc, root, value, present);
  }
  return doc as JSONObject;
}

function mergeDefaults(spec: unknown, defaults: JSONObject | undefined): JSONObject {
  const out: JSONObject = isObject(spec) ? clone(spec) as JSONObject : {};
  for (const [k, v] of Object.entries(defaults ?? {})) {
    const have = out[k];
    if (absent(have)) out[k] = clone(v);
    else if (isObject(have) && isObject(v)) out[k] = mergeDefaults(have, v);
  }
  return out;
}

/** What a manifest's scopes let an add-on do with a kind, all told. */
export interface Access {
  granted: boolean;
  whole: boolean;
  fields: string[];
  labels: boolean;
  delete: boolean;
  actions: string[];
}

/** What an add-on's manifest lets it read and change, held as the panel holds approved permissions. */
export class Grants {
  readonly permissions: Permissions;

  constructor(permissions: Permissions) {
    this.permissions = permissions;
  }

  /** Returns what the read or write scopes of a kind allow. */
  access(which: "read" | "write", kind: string): Access {
    const a: Access = { granted: false, whole: false, fields: [], labels: false, delete: false, actions: [] };
    for (const s of this.permissions[which] ?? []) {
      if (s.kind !== kind) continue;
      a.granted = true;
      if (!s.fields?.length && !s.labels && !s.delete && !s.actions?.length) {
        a.whole = true;
        continue;
      }
      a.fields.push(...(s.fields ?? []));
      a.labels ||= Boolean(s.labels);
      a.delete ||= Boolean(s.delete);
      for (const x of s.actions ?? []) if (!a.actions.includes(x)) a.actions.push(x);
    }
    return a;
  }

  /** Returns what the write scopes of a kind allow. */
  writes(kind: string): Access {
    return this.access("write", kind);
  }

  /**
   * Reports whether the add-on's token carries the permission for an
   * operation on a kind, which the panel checks before anything else:
   * create and update take fields to write, or labels for an update; delete
   * and actions take scopes that name them.
   */
  permits(op: Op, kind: string, action = ""): boolean {
    const a = this.writes(kind);
    if (op === "create") return a.whole || a.fields.length > 0;
    if (op === "update") return a.whole || a.fields.length > 0 || a.labels;
    if (op === "delete") return a.whole || a.delete;
    return a.whole || a.actions.includes(action);
  }

  /** Returns the fields of a kind the add-on may read, null for all of them, and whether it may read the kind at all. */
  canRead(kind: string): [string[] | null, boolean] {
    const read = this.access("read", kind);
    const write = this.access("write", kind);
    if (read.whole || write.whole) return [null, true];
    return [[...read.fields, ...write.fields], read.granted || write.granted];
  }

  /** Returns the fields of a kind the add-on may write, null for all of them, and whether it may write the kind at all. */
  canWrite(kind: string): [string[] | null, boolean] {
    const a = this.writes(kind);
    return [a.whole ? null : [...a.fields], a.granted];
  }

  /** Reports whether the add-on may read the labels of a kind. */
  canReadLabels(kind: string): boolean {
    return [this.access("read", kind), this.access("write", kind)].some((x) => x.whole || x.labels);
  }

  /** Returns what the add-on may see of a change: of a kind it may read, the fields it may read; of any other, what happens to which resource. */
  filterChange<S>(ch: ResourceChange<S>): ResourceChange<S> {
    const out: Doc = clone(ch) as unknown as Doc;
    const [fields, ok] = this.canRead(ch.kind);
    if (!ok) {
      for (const key of ["before", "after", "input", "output", "diff", "steps", "checks", "labels", "labelsBefore"]) delete out[key];
      return out as unknown as ResourceChange<S>;
    }
    for (const key of ["before", "after"]) if (key in out) out[key] = project(out[key], fields);
    delete out["input"];
    delete out["output"];
    if (fields !== null && Array.isArray(out["diff"])) out["diff"] = (out["diff"] as FieldDiff[]).filter((d) => pathAllowed(d.path, fields));
    if (!this.canReadLabels(ch.kind)) {
      delete out["labels"];
      delete out["labelsBefore"];
    }
    delete out["steps"];
    delete out["checks"];
    return out as unknown as ResourceChange<S>;
  }

  /** Returns what the add-on may see of a change set. */
  filterSet<S>(cs: ChangeSet<S>): ChangeSet<S> {
    const out = clone(cs);
    if (out.actor) {
      const a = out.actor;
      const kept: Actor = { type: a.type, name: a.name, source: a.source };
      if (a.id) kept.id = a.id;
      if (a.user) kept.user = a.user;
      out.actor = kept;
    }
    out.changes = (cs.changes ?? []).map((c) => this.filterChange(c));
    return out;
  }

  /** Returns what the add-on may read of a resource. */
  readable<S>(r: Resource<S>): Resource<S> {
    const [fields] = this.canRead(r.kind);
    const out: Doc = clone(r) as unknown as Doc;
    out["spec"] = project(out["spec"], fields);
    if (fields !== null && isObject(out["status"])) out["status"] = "phase" in out["status"] ? { phase: out["status"]["phase"] } : {};
    if (!this.canReadLabels(r.kind)) delete out["labels"];
    return out as unknown as Resource<S>;
  }
}

function relabels(ch: ResourceChange): boolean {
  if (ch.op === "create") return Object.keys(ch.labels ?? {}).length > 0;
  if (ch.op === "update" || ch.op === "action") return !same(ch.labels ?? {}, ch.labelsBefore ?? {});
  return false;
}

/** A change for a test to send the add-on, which the fake panel fills in as the panel plans changes. */
export type ChangeInput = Partial<Omit<ResourceChange, "kind">> & { kind: string };

/** A resource for a test to put in the fake panel. */
export type ResourceInput = Partial<Omit<Resource, "kind">> & { deleted?: boolean };

/** A resource the fake panel holds. */
export type Held = Resource & { deleted?: boolean };

/** How changeSet makes a change set. */
export interface ChangeSetOptions {
  effects?: Effect[];
  title?: string;
  state?: string;
  actor?: Actor;
}

/** What the add-on asked for through its panel client. */
export interface Submitted {
  op: Op;
  kind: string;
  id: string;
  action: string;
  spec: JSONObject | undefined;
  input: JSONValue | undefined;
  labels: Record<string, string> | undefined;
  dryRun: boolean;
}

/** A route's or a screen's answer: the status, the headers and the body. */
export interface Answer {
  status: number;
  headers: IncomingHttpHeaders;
  body: Buffer;
}

/** A panel that calls one add-on, and answers its API calls. */
export class FakePanel {
  readonly addon: Addon;
  readonly manifest: Manifest;
  readonly grants: Grants;
  /** The add-on's name in the pipeline: what labels its contributions. */
  readonly instance: string;
  readonly dir: string;
  /** The directory a kind's plans write in, which the fake panel gives the add-on as its own. */
  readonly kindDir: string;
  /** The resources the fake panel holds, by ID. */
  readonly objects = new Map<string, Held>();
  /** The secrets the fake panel keeps, by <owner resource ID>/<name>. */
  readonly secrets = new Map<string, string>();
  /** What the add-on asked for through its panel client, in order. */
  readonly submitted: Submitted[] = [];
  #defaults = new Map<string, JSONObject>();
  #titles = new Map<string, string>();
  #planners: ((cs: ChangeSet) => void)[] = [];
  #keys = new Map<string, [number, ChangeSet]>();
  #serial = 0;
  #servers: Server[] = [];
  #addonSock: string;
  #apiSock: string;
  #previousPanel: Panel | undefined;

  private constructor(addon: Addon, kindDir: string | undefined) {
    this.addon = addon;
    this.manifest = addon.manifest();
    this.grants = new Grants(this.manifest.permissions ?? {});
    this.instance = this.manifest.id;
    // Unix socket paths are short, so the sockets go in /tmp.
    this.dir = mkdtempSync("/tmp/addontest");
    this.kindDir = kindDir ?? join(this.dir, "kinds");
    mkdirSync(this.kindDir, { recursive: true });
    this.#addonSock = join(this.dir, "addon.sock");
    this.#apiSock = join(this.dir, "panel.sock");
  }

  /** Starts a fake panel for an add-on, after checking its manifest as the panel does. */
  static async start(addon: Addon, opts: { kindDir?: string } = {}): Promise<FakePanel> {
    const problems = addon.validateManifest();
    if (problems.length) throw fail("the panel would refuse the manifest:\n- " + problems.join("\n- "));
    const p = new FakePanel(addon, opts.kindDir);
    p.#servers.push(await addon.listen(p.#addonSock));
    const api = createServer((req, res) => void p.#serveAPI(req, res));
    await new Promise<void>((resolve) => api.listen(p.#apiSock, resolve));
    p.#servers.push(api);
    // The add-on calls this panel while the test runs, and what it called
    // before once the test is done.
    p.#previousPanel = addon.panel;
    addon.panel = new Panel(p.#apiSock, token);
    return p;
  }

  /** Waits for the add-on's observe hooks, stops serving and removes the sockets. */
  async close(): Promise<void> {
    await this.addon.wait();
    await Promise.all(this.#servers.map((s) => new Promise<void>((resolve) => {
      s.close(() => resolve());
      s.closeAllConnections();
    })));
    this.addon.panel = this.#previousPanel;
    rmSync(this.dir, { recursive: true, force: true });
  }

  // Shaping what the panel holds and plans.

  /**
   * Says what a kind fills in by itself for a new resource's fields that are
   * left out, as the panel's kinds do. The panel holds an add-on to the
   * fields it may set only beyond these.
   */
  defaults(kind: string, spec: JSONObject): void {
    this.#defaults.set(kind, clone(spec));
  }

  /**
   * Says what a kind is called, as the panel's kinds say, for the titles of
   * change sets: Create backup policy. A kind of the add-on's own is called
   * what its manifest says, and any other by the last part of its name until
   * a test says otherwise.
   */
  kindTitle(kind: string, title: string): void {
    this.#titles.set(kind, title);
  }

  /**
   * Has fn shape the change sets the panel plans for the add-on's requests
   * before it answers them, as the panel's modules and hooks would: add
   * effects, add changes, raise the risk.
   */
  onChange(fn: (cs: ChangeSet) => void): void {
    this.#planners.push(fn);
  }

  #next(prefix: string): string {
    return `${prefix}${String(++this.#serial).padStart(4, "0")}`;
  }

  #kindTitle(kind: string): string {
    const titled = this.#titles.get(kind);
    if (titled) return titled.toLowerCase();
    const own = (this.manifest.kinds ?? []).find((k) => k.name === kind && k.title);
    if (own) return own.title.toLowerCase();
    return (kind.split(".").pop() ?? kind).replaceAll("_", " ");
  }

  #actionRisk(kind: string, action: string): Risk {
    const k = (this.manifest.kinds ?? []).find((x) => x.name === kind);
    return k?.actions?.find((a) => a.name === action)?.risk ?? "medium";
  }

  #title(ch: ResourceChange): string {
    let verb: string;
    if (ch.op === "action") {
      const name = ch.action || "act";
      verb = name.slice(0, 1).toUpperCase() + name.slice(1).replaceAll("_", " ");
    } else verb = { create: "Create", update: "Update", delete: "Delete" }[ch.op] ?? ch.op;
    return `${verb} ${this.#kindTitle(ch.kind)}`;
  }

  #risk(ch: ResourceChange): Risk {
    if (ch.op === "action") return this.#actionRisk(ch.kind, ch.action ?? "");
    return ch.op === "delete" ? "high" : "low";
  }

  #complete(ch: ChangeInput, state: string): ResourceChange {
    const out: ResourceChange = { op: "update", id: "", scope: { level: "server" }, source: { type: "request" }, ...clone(ch) };
    if ((out.op === "create" || out.op === "update") && !out.diff) out.diff = diff(out.op === "create" ? undefined : out.before, out.after);
    // A change's state is how far carrying it out got, which only an applied
    // change set's changes have: all of them are in place.
    if (state === "applied" && !out.state) out.state = "done";
    return out;
  }

  /**
   * Returns a change set as the panel plans one, with changes filled in as
   * it fills them: a scope, a source, and a diff of their settings, and a
   * title and a risk from what they do. Hooks are sent what the add-on may
   * read of it.
   */
  changeSet(changes: ChangeInput[], opts: ChangeSetOptions = {}): ChangeSet {
    const state = opts.state ?? "planned";
    const completed = changes.map((c) => this.#complete(c, state));
    let title = opts.title ?? "";
    if (!title && completed.length) {
      const titles = completed.map((c) => this.#title(c));
      title = titles[0] ?? "";
      const second = titles[1] ?? "";
      if (titles.length === 2) title += " and " + second.slice(0, 1).toLowerCase() + second.slice(1);
      else if (titles.length > 2) title += ` and ${titles.length - 1} more changes`;
    }
    const risk = completed.map((c) => this.#risk(c)).reduce<Risk>((a, b) => (risks.indexOf(b) > risks.indexOf(a) ? b : a), "low");
    const now = new Date().toISOString().replace(/\.\d+Z$/, "Z");
    const cs: ChangeSet = {
      id: this.#next("chg_test"), title, actor: clone(opts.actor ?? actor), changes: completed,
      effects: clone(opts.effects ?? []), risk, estimate: { downloadBytes: 0, diskBytes: 0, memoryBytes: 0 }, state, createdAt: now,
    };
    if (state === "applied") cs.appliedAt = now;
    return cs;
  }

  // Calling the add-on.

  #declared(kind: string, point: string): void {
    const hooks = this.manifest.hooks ?? [];
    const found = hooks.some((h) => h.kind === kind && (kind === "system" ? h.point === point : matchPoint(h.point, point)));
    if (!found) throw fail(`the manifest declares no ${kind} hook at ${point}, so the panel would never call it`);
  }

  #exchange(method: string, path: string, body: Buffer | undefined, extra: Record<string, string>, chunked: boolean): Promise<Answer> {
    return new Promise((resolve, reject) => {
      const head: Record<string, string | number> = { ...extra };
      if (body && chunked) head["Transfer-Encoding"] = "chunked";
      else if (body) head["Content-Length"] = body.length;
      const req = httpRequest({ socketPath: this.#addonSock, method, path, headers: head }, (res) => {
        const chunks: Buffer[] = [];
        res.on("data", (c: Buffer) => chunks.push(c));
        res.on("error", reject);
        res.on("end", () => resolve({ status: res.statusCode ?? 500, headers: res.headers, body: Buffer.concat(chunks) }));
      });
      req.on("error", reject);
      if (body && chunked) {
        // The panel passes a body on as it comes, without its length.
        for (let i = 0; i < body.length; i += 16 << 10) req.write(body.subarray(i, i + (16 << 10)));
      } else if (body) req.write(body);
      req.end();
    });
  }

  async #call(path: string, body: unknown): Promise<unknown> {
    const res = await this.#exchange("POST", path, Buffer.from(JSON.stringify(body)), {
      "Content-Type": "application/json", "Racksail-Hook-API": apiVersions[0],
    }, false);
    let out: unknown = {};
    try {
      out = res.body.length ? JSON.parse(res.body.toString("utf8")) : {};
    } catch {
      throw fail(`the add-on's answer isn't JSON: ${res.body.subarray(0, 200).toString("utf8")}`);
    }
    if (res.status >= 300) throw new Failure(res.status, out);
    return out;
  }

  async #hook(kind: string, point: string, body: Doc): Promise<Doc> {
    const out = await this.#call("/hooks/" + encodeURIComponent(point), { point, kind, actor, ...body });
    if (!isObject(out)) throw fail(`the ${kind} hook at ${point} answered something that isn't an object`);
    return out;
  }

  /** Asks the add-on how it is, and checks the answer. */
  async health(): Promise<Health> {
    const res = await this.#exchange("GET", "/health", undefined, {}, false);
    const h: unknown = JSON.parse(res.body.toString("utf8"));
    if (!isObject(h) || (h["status"] !== "ok" && h["status"] !== "degraded") || h["version"] !== this.manifest.version ||
      !(apiVersions as readonly unknown[]).includes(h["apiVersion"])) {
      throw fail(`the health check answered ${JSON.stringify(h)}; the manifest says version ${this.manifest.version}`);
    }
    return h as unknown as Health;
  }

  /** Runs the validate hook at point on one change, as the panel does: with only what the add-on may read of it. Returns whether it refused the change, and why. */
  validate(point: string, change: ChangeInput): Promise<{ denied: boolean; reason: string }> {
    return this.validateSet(point, this.changeSet([change]), 0);
  }

  /** Runs the validate hook at point on the change at index of a change set, such as one changeSet made. */
  async validateSet(point: string, cs: ChangeSet, index: number): Promise<{ denied: boolean; reason: string }> {
    this.#declared("validate", point);
    const reply = await this.#hook("validate", point, { changeSet: this.grants.filterSet(cs), change: index });
    if ("changeSet" in reply || "config" in reply) throw fail("a validate hook answered with a change set or configuration, which the panel ignores");
    return { denied: Boolean(reply["deny"]), reason: typeof reply["reason"] === "string" ? reply["reason"] : "" };
  }

  /** Runs the validate hook at a point outside the change pipeline, such as auth.login.validate, with data describing what is checked. */
  async check(point: string, data: JSONValue): Promise<{ denied: boolean; reason: string }> {
    this.#declared("validate", point);
    const reply = await this.#hook("validate", point, { data });
    return { denied: Boolean(reply["deny"]), reason: typeof reply["reason"] === "string" ? reply["reason"] : "" };
  }

  /** Runs the modify hook at point on changes, and returns the change set as the panel takes the hook's answer into it. */
  modify(point: string, ...changes: ChangeInput[]): Promise<ChangeSet> {
    return this.modifySet(point, this.changeSet(changes), ...changes.map((_, i) => i));
  }

  /**
   * Runs the modify hook at point on the changes at indexes of a change set,
   * and returns the change set as the panel takes the hook's answer into it:
   * new settings for those changes in the fields the add-on may write, and
   * the creates, updates, deletes and effects it added, as far as its
   * permissions allow. What it may not write fails the test; what the panel
   * ignores, such as anything else it changed, is left out.
   */
  async modifySet(point: string, cs: ChangeSet, ...indexes: number[]): Promise<ChangeSet> {
    this.#declared("modify", point);
    const work = clone(cs);
    const sent = this.grants.filterSet(work);
    const reply = await this.#hook("modify", point, { changeSet: sent, changes: indexes });
    const answer = reply["changeSet"];
    if (absent(answer)) return work;
    if (!isObject(answer)) throw fail("the modify hook's change set isn't an object");
    try {
      this.#merge(work, answer, indexes, point);
    } catch (e) {
      if (e instanceof Refused) throw fail(`the panel would refuse the hook's answer: ${e.message}`);
      throw e;
    }
    return work;
  }

  #merge(work: ChangeSet, answer: Doc, mine: number[], point: string): void {
    const got = Array.isArray(answer["changes"]) ? (answer["changes"] as unknown[]) : [];
    const n = work.changes.length;
    if (got.length < n) throw new Refused(422, "addons.bad_answer", `the add-on's answer has ${got.length} changes, fewer than the ${n} it was sent`);
    const source: Source = { type: "addon", name: this.instance, hook: point };
    const changed: number[] = [];
    const added: number[] = [];
    for (const i of mine) {
      const ch = work.changes[i];
      if (!ch) continue;
      const [fields, ok] = this.grants.canWrite(ch.kind);
      if (!ok) continue;
      const [readable] = this.grants.canRead(ch.kind);
      const answered = got[i];
      const seen = project(ch.after, readable);
      const returned = isObject(answered) ? answered["after"] : undefined;
      if (same(seen, returned)) continue;
      if (ch.op === "delete") throw new Refused(422, "addons.bad_answer", `the add-on changed the spec of ${ch.id}, which is being deleted`);
      ch.after = applyDiffs(ch.after, returned, diff(seen, returned), fields);
      ch.diff = ch.op === "update" ? diff(ch.before, ch.after) : diff(undefined, ch.after);
      changed.push(i);
    }
    for (const raw of got.slice(n)) {
      if (!isObject(raw)) throw new Refused(422, "changes.bad_contribution", "the add-on added a change that isn't an object");
      const change = this.#takeAdded(work.changes, n, clone(raw) as unknown as ResourceChange);
      change.source = source;
      changed.push(work.changes.length);
      work.changes.push(change);
    }
    const effects = (work.effects ??= []);
    const answered = Array.isArray(answer["effects"]) ? (answer["effects"] as unknown[]) : [];
    for (const e of answered.slice(effects.length)) {
      if (!isObject(e)) throw new Refused(422, "changes.bad_contribution", "the add-on added an effect that isn't an object");
      added.push(effects.length);
      effects.push({ ...(clone(e) as unknown as Effect), contributor: "addon:" + this.instance });
    }
    if (changed.length || added.length) {
      const c: Contribution = { source, summary: `${this.manifest.name} ${this.manifest.version} changed the plan` };
      if (changed.length) c.changes = changed;
      if (added.length) c.effects = added;
      (work.contributions ??= []).push(c);
    }
    for (const c of work.changes.slice(n)) {
      const r = this.#risk(c);
      if (risks.indexOf(r) > risks.indexOf(work.risk)) work.risk = r;
    }
  }

  // A resource as the change set leaves it before what the hook added: as
  // the panel holds it, then as each change before plans it.
  #planned(changes: ResourceChange[], n: number, rid: string): Held | undefined {
    let r = clone(this.objects.get(rid));
    if (r?.deleted) r = undefined;
    changes.forEach((c, i) => {
      if (c.id !== rid) return;
      if (c.op === "create" || (i < n && c.source?.type === "request")) {
        r = { id: rid, kind: c.kind, scope: c.scope ?? { level: "server" }, labels: clone(c.labels ?? {}), spec: clone(c.after ?? {}),
          generation: 1, revision: 1, createdAt: "", updatedAt: "" };
        if (c.op === "delete") r.deleted = true;
      } else if (r && c.op === "update") {
        if (c.after !== undefined) r.spec = clone(c.after);
        if (c.labels !== undefined) r.labels = clone(c.labels);
      } else if (r && c.op === "delete") r.deleted = true;
    });
    return r;
  }

  #takeAdded(changes: ResourceChange[], n: number, added: ResourceChange): ResourceChange {
    const kind = added.kind ?? "";
    const op: string = added.op ?? "";
    const a = this.grants.writes(kind);
    if (!a.granted) throw new Refused(403, "addons.field_denied", `the add-on added a change to a ${kind}, which it may not change`);
    if (op !== "create" && op !== "update" && op !== "delete") {
      if (!(a.whole || a.actions.includes(added.action ?? ""))) {
        throw new Refused(403, "addons.action_denied", `the add-on added the ${added.action} action of a ${kind}, which it may not run`);
      }
      throw new Refused(422, "changes.bad_contribution", "hooks can add creates, updates and deletes, not actions");
    }
    if (added.action || added.input || added.steps?.length || added.checks?.length) {
      throw new Refused(422, "changes.bad_contribution", "a change the hook added carries an action's input, steps or checks");
    }
    added.scope ??= { level: "server" };
    if (op === "create") {
      if (added.id && this.#planned(changes, n, added.id)) {
        throw new Refused(409, "core.already_exists", `the add-on added a create of ${added.id}, which exists already`);
      }
      if (!added.id) added.id = this.#next((kind.split(".").pop() ?? kind).replaceAll("_", "").slice(0, 6) + "_test");
      if (!a.whole) {
        if (Object.keys(added.labels ?? {}).length && !a.labels) {
          throw new Refused(403, "addons.labels_denied", `the add-on set the labels of a ${kind}, which it may not change`);
        }
        for (const d of diff(undefined, added.after)) {
          if (!pathAllowed(d.path, a.fields)) throw new Refused(403, "addons.field_denied", `the add-on set ${d.path} of a ${kind}, which it may not change`);
        }
      }
      added.after = mergeDefaults(added.after, this.#defaults.get(kind));
      added.diff = diff(undefined, added.after);
      return added;
    }
    const current = this.#planned(changes, n, added.id ?? "");
    if (!current || current.kind !== kind || current.deleted) {
      throw new Refused(404, "core.not_found", `the add-on added a change to ${added.id}, which isn't a ${kind} it can change`);
    }
    added.scope = current.scope;
    added.before = clone(current.spec);
    if (op === "delete") {
      if (!(a.whole || a.delete)) throw new Refused(403, "addons.delete_denied", `the add-on added a delete of a ${kind}, which it may not delete`);
      delete added.after;
      return added;
    }
    if (added.labels !== undefined && !same(added.labels, current.labels ?? {}) && !(a.whole || a.labels)) {
      throw new Refused(403, "addons.labels_denied", `the add-on set the labels of a ${kind}, which it may not change`);
    }
    added.labelsBefore = clone(current.labels ?? {});
    if (absent(added.after)) added.after = clone(current.spec);
    else if (!a.whole) {
      const [readable] = this.grants.canRead(kind);
      const seen = project(current.spec, readable);
      added.after = applyDiffs(current.spec, added.after, diff(seen, added.after), a.fields);
    }
    added.diff = diff(added.before, added.after);
    return added;
  }

  /** Runs the observe hooks at point on changes once they are applied, and waits for their work. */
  observe(point: string, ...changes: ChangeInput[]): Promise<void> {
    return this.observeSet(point, this.changeSet(changes, { state: "applied" }), ...changes.map((_, i) => i));
  }

  /** Runs the observe hooks at point on the changes at indexes of a change set, and waits for their work. */
  async observeSet(point: string, cs: ChangeSet, ...indexes: number[]): Promise<void> {
    this.#declared("observe", point);
    await this.#hook("observe", point, { changeSet: this.grants.filterSet(cs), changes: indexes });
    await this.addon.wait();
  }

  /** Runs the observe hooks at a point outside the change pipeline, such as backups.run.after, with data describing what happened, and waits for their work. */
  async notify(point: string, data: JSONValue): Promise<void> {
    this.#declared("observe", point);
    await this.#hook("observe", point, { data });
    await this.addon.wait();
  }

  /** Runs the system hook at point, and returns the patched configuration. */
  async system(point: string, service: string, config: JSONObject): Promise<JSONObject> {
    this.#declared("system", point);
    const reply = await this.#call("/hooks/" + encodeURIComponent(point), { point, kind: "system", config: { service, config } });
    if (!isObject(reply) || !isObject(reply["config"])) throw fail("the hook returned no configuration");
    return reply["config"] as JSONObject;
  }

  /** Calls a method of a capability the add-on provides, with the settings an admin saved and what the method takes; T is the shape of its answer. */
  async provide<T = JSONObject>(capability: string, method: string, settings: JSONObject = {}, input: JSONValue = {}): Promise<T> {
    if (!(this.manifest.provides ?? []).includes(capability as never)) {
      throw fail(`the manifest doesn't provide ${capability}, so the panel would never call it`);
    }
    return (await this.#call(`/provide/${capability}/${method}`, { input: { settings, input } })) as T;
  }

  #kindCall(resource: Partial<KindResource> & { kind: string }, action: KindAction | undefined, results?: unknown[]): Doc {
    if (!(this.manifest.kinds ?? []).some((k) => k.name === resource.kind)) throw fail(`the manifest adds no kind ${resource.kind}`);
    const body: Doc = { resource: { scope: { level: "server" }, generation: 1, spec: {}, ...resource }, dir: this.kindDir };
    if (action) body["action"] = action;
    if (results) body["results"] = results;
    return body;
  }

  /** Asks for the plan of a resource of a kind the add-on adds, and checks its steps as the panel does. */
  async plan(resource: Partial<KindResource> & { kind: string }, action?: KindAction): Promise<KindPlan> {
    const plan = await this.#call(`/kinds/${resource.kind}/plan`, this.#kindCall(resource, action));
    if (!isObject(plan)) throw fail("the plan isn't an object");
    const problems = checkSteps(this.kindDir, Array.isArray(plan["steps"]) ? plan["steps"] : []);
    if (problems.length) throw fail("the panel would refuse the plan: " + problems.join("; "));
    return plan as unknown as KindPlan;
  }

  /** Plans a resource, carries out the plan's steps in kindDir, and has the add-on apply it with what they returned. */
  async apply(resource: Partial<KindResource> & { kind: string }, action?: KindAction): Promise<{ plan: KindPlan; applied: KindApplied }> {
    const plan = await this.plan(resource, action);
    const results = (plan.steps ?? []).map((s) => ({ step: s, ...run(s) }));
    const applied = await this.#call(`/kinds/${resource.kind}/apply`, this.#kindCall(resource, action, results));
    return { plan, applied: applied as KindApplied };
  }

  /**
   * Calls one of the add-on's routes as the panel passes a request for
   * /api/v1/addons/<id>/<path> on, with who asks and the body in chunks. A
   * body that is a string or bytes goes as it is; anything else as JSON.
   */
  request(method: string, path: string, body?: unknown, who: Actor | null = actor): Promise<Answer> {
    const rest = "/" + path.replace(/^\/+/, "");
    const want = rest.split("?")[0] ?? "";
    const upper = method.toUpperCase();
    if (!(this.manifest.routes ?? []).some((r) => r.method === upper && matchRoute(r.path, want))) {
      throw fail(`the manifest declares no route ${upper} ${rest}, so the panel would refuse the request`);
    }
    return this.#raw(upper, "/routes" + rest, body, who);
  }

  /** Asks for one of the add-on's screens, as the panel does for the frame it shows it in. */
  screen(path: string, who: Actor | null = actor): Promise<Answer> {
    return this.#raw("GET", "/ui/" + path.replace(/^\/+/, ""), undefined, who, {
      "Racksail-Frame-Base": `https://panel.test/api/v1/addons/${this.manifest.id}/frames/frame_test/`,
      "Racksail-Nonce": "nonce-test",
    });
  }

  #raw(method: string, path: string, body: unknown, who: Actor | null, extra: Record<string, string> = {}): Promise<Answer> {
    const head: Record<string, string> = {
      "Racksail-Request-Id": "req_test", "Racksail-Hook-API": apiVersions[0], "Racksail-Actor": who ? JSON.stringify(who) : "{}", ...extra,
    };
    let raw: Buffer | undefined;
    if (typeof body === "string" || body instanceof Uint8Array) raw = Buffer.from(body);
    else if (body !== undefined) {
      raw = Buffer.from(JSON.stringify(body));
      head["Content-Type"] = "application/json";
    }
    return this.#exchange(method, path, raw?.length ? raw : undefined, head, true);
  }

  // The API the add-on calls.

  /**
   * Puts a resource in the fake panel for the add-on to read and change
   * through its panel client, and returns its ID. A resource without an ID
   * gets one made from its kind, and one without a scope belongs to the
   * server.
   */
  put(kind: string, resource: ResourceInput): string {
    const r = clone(resource) as Partial<Held>;
    const id = r.id || this.#next((kind.split(".").pop() ?? kind).replaceAll("_", "") + "_test");
    const now = new Date().toISOString().replace(/\.\d+Z$/, "Z");
    const held: Held = {
      ...r, id, kind, scope: r.scope ?? { level: "server" }, spec: r.spec ?? {}, labels: r.labels ?? {},
      createdAt: r.createdAt ?? now, updatedAt: now, generation: (r.generation ?? 0) + 1, revision: (r.revision ?? 0) + 1,
    };
    this.objects.set(id, held);
    return id;
  }

  /** Returns a resource the fake panel holds, as the add-on's changes left it, or undefined. */
  resource(id: string): Held | undefined {
    return clone(this.objects.get(id));
  }

  /** Keeps a secret, <owner resource ID>/<name>, for the add-on to read. */
  putSecret(ref: string, value: string): void {
    this.secrets.set(ref, value);
  }

  /**
   * Sets secret fields of a resource the fake panel holds as a change that
   * brought their values would: each value is kept as one of the resource's
   * secrets and the field holds its reference, which it returns by field.
   * The fields are dotted paths, such as a kind's secret fields.
   */
  putSecrets(id: string, values: Record<string, string>): Record<string, string> {
    const r = this.objects.get(id);
    if (!r) return {};
    const cs = this.#next("chg_test");
    const refs: Record<string, string> = {};
    for (const [path, value] of Object.entries(values)) {
      const ref = secretRef(id, path, cs);
      this.secrets.set(ref, value);
      setPath(r.spec, path, ref);
      refs[path] = ref;
    }
    return refs;
  }

  /**
   * Does with the values a change brings what the panel does. For a kind
   * the add-on adds, each is the value of one of its secret fields, kept as
   * a secret named for the field and the change set, whose reference the
   * field then holds; a secret field never holds a value itself. Other
   * kinds' values are kept by the name they came with. It returns the
   * values by reference.
   */
  #keepSecrets(change: ResourceChange, cs: string, values: Record<string, string>): Map<string, string> {
    const kept = new Map<string, string>();
    const decl = (this.manifest.kinds ?? []).find((k) => k.name === change.kind);
    if (!decl || change.op === "delete" || change.op === "action") {
      for (const [name, value] of Object.entries(values)) kept.set(`${change.id}/${name}`, value);
      return kept;
    }
    const fields = decl.secrets ?? [];
    const doc = change.after;
    if (!isObject(doc)) throw new Refused(422, "core.invalid", `The settings of a ${change.kind} must be an object.`);
    for (const path of fields) {
      const v = pathValue(doc, path);
      if (typeof v === "string" && v !== "" && !v.startsWith(`${change.id}/`)) {
        throw new Refused(422, "core.invalid", `${path} of a ${change.kind} holds a reference to one of the resource's own secrets, and its value is sent separately, in secrets.`);
      }
    }
    for (const [path, value] of Object.entries(values)) {
      if (!fields.includes(path)) throw new Refused(422, "core.invalid", `${path} isn't a secret field of ${change.kind}.`);
      let field = "";
      if (value !== "") {
        field = secretRef(change.id, path, cs);
        kept.set(field, value);
      }
      setPath(doc, path, field);
    }
    return kept;
  }

  #addonActor(): Actor {
    return { type: "addon", id: "addon_test", name: this.manifest.id, source: "addon" };
  }

  /**
   * Refuses a change the add-on asked for that its permissions don't allow,
   * as the panel does: a scope covering the whole kind allows anything; one
   * with limits allows its fields, beyond what the kind fills in by itself
   * for a new resource, and deleting, actions and labels only as far as it
   * names them. Without the permission for the operation at all, the panel
   * refuses it as forbidden.
   */
  checkWrite(change: ResourceChange): void {
    const { kind, op } = change;
    const name = this.manifest.name;
    if (!this.grants.permits(op, kind, change.action ?? "")) {
      const what = { create: "create", update: "change", delete: "delete" }[op as string] ?? `run the ${change.action} action of`;
      throw new Refused(403, "core.forbidden", `${name} may not ${what} a ${kind}.`);
    }
    const a = this.grants.writes(kind);
    // Deleting and running an action carry no change of a field to check:
    // what an action does is its kind's to say.
    if (a.whole || op === "delete" || op === "action") return;
    if (relabels(change) && !a.labels) throw new Refused(403, "addons.labels_denied", `${name} may not change the labels of a ${kind}.`);
    const diffs = op === "create"
      ? diff(mergeDefaults(project(change.after, a.fields), this.#defaults.get(kind)), change.after)
      : diff(change.before, change.after);
    for (const d of diffs) {
      if (!pathAllowed(d.path, a.fields)) throw new Refused(403, "addons.field_denied", `${name} may not change ${d.path} of a ${kind}.`);
    }
  }

  // Records a change the add-on asked for, plans its change set as the
  // panel would, and applies it unless it is a dry run.
  #answer(change: ResourceChange, dryRun: boolean, key: string, secrets: Record<string, string> = {}): [number, ChangeSet] {
    const kept = key ? this.#keys.get(key) : undefined;
    if (kept) return kept;
    this.checkWrite(change);
    const id = this.#next("chg_api");
    const values = this.#keepSecrets(change, id, secrets);
    this.submitted.push({
      op: change.op, kind: change.kind, id: change.id, action: change.action ?? "", spec: clone(change.after),
      input: clone(change.input), labels: clone(change.labels), dryRun,
    });
    const cs = this.changeSet([change], { state: dryRun ? "planned" : "applied", actor: this.#addonActor() });
    cs.id = id;
    if (dryRun) cs.dryRun = true;
    for (const fn of this.#planners) fn(cs);
    if (!dryRun) {
      this.#apply(cs);
      for (const [ref, value] of values) this.secrets.set(ref, value);
    }
    const answer: [number, ChangeSet] = [dryRun ? 200 : 202, this.grants.filterSet(cs)];
    if (key) this.#keys.set(key, answer);
    return answer;
  }

  #apply(cs: ChangeSet): void {
    for (const ch of cs.changes) {
      const r = this.objects.get(ch.id);
      if (ch.op === "create") {
        ch.id = this.put(ch.kind, { id: ch.id, spec: ch.after ?? {}, labels: ch.labels ?? {}, scope: ch.scope });
        ch.revision = 1;
      } else if (ch.op === "update" && r) {
        r.spec = clone(ch.after ?? {});
        if (ch.labels !== undefined) r.labels = clone(ch.labels);
        this.put(ch.kind, r);
      } else if (ch.op === "delete" && r) r.deleted = true;
    }
    const last = this.submitted[this.submitted.length - 1];
    if (last) last.id = cs.changes[0]?.id ?? "";
  }

  async #serveAPI(req: IncomingMessage, res: ServerResponse): Promise<void> {
    const send = (status: number, body: unknown, extra: Record<string, string> = {}) => {
      const raw = Buffer.from(JSON.stringify(body));
      res.writeHead(status, { ...extra, "Content-Type": status < 400 ? "application/json" : "application/problem+json", "Content-Length": raw.length });
      res.end(raw);
    };
    let body: unknown;
    try {
      const raw = await readBody(req);
      body = raw.length ? JSON.parse(raw.toString("utf8")) : {};
    } catch (e) {
      const why = e instanceof Error ? e.message : String(e);
      res.shouldKeepAlive = false;
      return send(400, problem(400, "core.bad_request", `The request couldn't be read: ${why}.`));
    }
    try {
      const [status, out, extra] = this.#route(req, body);
      return send(status, out, extra);
    } catch (e) {
      if (e instanceof Refused) return send(e.status, problem(e.status, e.code, e.message));
      return send(500, problem(500, "core.internal", e instanceof Error ? e.message : String(e)));
    }
  }

  #route(req: IncomingMessage, body: unknown): [number, unknown, Record<string, string>?] {
    const method = req.method ?? "GET";
    const p = (status: number, code: string, detail: string): [number, unknown] => [status, problem(status, code, detail)];
    if (req.headers.authorization !== "Bearer " + token) return p(401, "addons.bad_token", "The request doesn't carry the token of a running add-on.");
    const url = new URL(req.url ?? "/", "http://panel");
    const parts = url.pathname.replace(/^\/+|\/+$/g, "").split("/").map((x) => decodeURIComponent(x));
    const query = url.searchParams;
    if (method === "GET" && parts[0] === "secrets") return this.#secret(parts.slice(1).join("/"));
    if (method === "GET" && parts.slice(0, 3).join("/") === "api/v1/resources" && parts.length === 4) {
      const r = this.objects.get(parts[3] ?? "");
      if (!r || r.deleted || !this.grants.canRead(r.kind)[1]) return p(404, "core.not_found", `${parts[3]} doesn't exist or was deleted.`);
      return [200, this.grants.readable(r)];
    }
    if (parts.slice(0, 3).join("/") !== "api/v1/kinds" || parts.length < 4) return p(404, "core.not_found", `The path ${url.pathname} doesn't exist or was deleted.`);
    const kind = parts[3] ?? "";
    if (parts.length === 4 && method === "GET") return [200, { name: kind, path: `/api/v1/kinds/${kind}/resources` }];
    if (parts.length < 5 || parts[4] !== "resources") return p(404, "core.not_found", `The path ${url.pathname} doesn't exist or was deleted.`);
    const rid = parts[5] ?? "";
    const dryRun = query.getAll("dryRun").join(",") === "true";
    const key = typeof req.headers["idempotency-key"] === "string" ? req.headers["idempotency-key"] : "";
    // The pipeline looks up an idempotency key before it reads anything, so
    // a retry gets the first answer even once the resource is gone.
    const kept = key && method !== "GET" ? this.#keys.get(key) : undefined;
    if (kept) return kept;
    if (parts.length === 5 && method === "GET") return this.#list(kind, query);
    if (parts.length === 6 && method === "GET") return [200, this.grants.readable(this.#find(kind, rid, "read"))];
    if (parts.length === 5 && method === "POST") return this.#create(kind, body, dryRun, key);
    if (parts.length === 6 && method === "PUT") return this.#update(kind, rid, body, dryRun, key);
    if (parts.length === 6 && method === "DELETE") {
      const r = this.#find(kind, rid, "delete");
      return this.#answer({ op: "delete", kind, id: rid, scope: r.scope, before: r.spec, revision: r.revision, source: { type: "request" } }, dryRun, key);
    }
    if (parts.length === 8 && parts[6] === "actions" && method === "POST") {
      const action = parts[7] ?? "";
      const r = this.#find(kind, rid, "action", action);
      return this.#answer({
        op: "action", kind, id: rid, action, scope: r.scope, input: body as JSONValue, before: r.spec, after: r.spec,
        revision: r.revision, labels: r.labels ?? {}, labelsBefore: r.labels ?? {}, source: { type: "request" },
      }, dryRun, key);
    }
    return p(405, "core.method_not_allowed", `${url.pathname} doesn't accept ${method}.`);
  }

  // The permission for the operation comes before the resource, as the
  // panel checks it.
  #find(kind: string, rid: string, op: "read" | Op, action = ""): Held {
    const name = this.manifest.name;
    if (op === "read" && !this.grants.canRead(kind)[1]) throw new Refused(403, "core.forbidden", `${name} may not read a ${kind}.`);
    if (op !== "read" && !this.grants.permits(op, kind, action)) {
      const what = op === "update" ? "change" : op === "delete" ? "delete" : `run the ${action} action of`;
      throw new Refused(403, "core.forbidden", `${name} may not ${what} a ${kind}.`);
    }
    const r = this.objects.get(rid);
    if (!r || r.kind !== kind || r.deleted) throw new Refused(404, "core.not_found", `The ${kind} ${rid} doesn't exist or was deleted.`);
    return clone(r);
  }

  #secret(ref: string): [number, unknown, Record<string, string>?] {
    if (!this.grants.permissions.secrets) return [403, problem(403, "addons.no_secrets", `${this.manifest.name} wasn't allowed to read secrets.`)];
    const owner = this.objects.get(ref.split("/")[0] ?? "");
    const value = this.secrets.get(ref);
    // One that may see some fields of a kind reads only the secrets those
    // fields hold.
    const [fields, readable] = owner ? this.grants.canRead(owner.kind) : [null, false];
    if (!owner || owner.deleted || !readable || value === undefined || (fields !== null && !holdsRef(project(owner.spec, fields), ref))) {
      return [404, problem(404, "core.not_found", `${ref} doesn't exist or was deleted.`)];
    }
    return [200, { ref, value }, { "Cache-Control": "no-store" }];
  }

  #list(kind: string, query: URLSearchParams): [number, unknown] {
    const name = this.manifest.name;
    const [fields, ok] = this.grants.canRead(kind);
    if (!ok) return [403, problem(403, "core.forbidden", `${name} may not read a ${kind}.`)];
    const by = (what: string) => problem(403, "addons.query_denied", `${name} may only search, filter and sort a ${kind} list by what it may read, not by ${what}.`);
    if (fields !== null && query.has("q")) return [403, by("q")];
    const selectors = query.getAll("label");
    if (selectors.length && !this.grants.canReadLabels(kind)) return [403, by("label")];
    const labelled = (r: Held) => selectors.every((sel) => {
      const at = sel.indexOf("=");
      const k = at < 0 ? sel : sel.slice(0, at);
      const labels = r.labels ?? {};
      return Object.hasOwn(labels, k) && (at < 0 || labels[k] === sel.slice(at + 1));
    });
    let items = [...this.objects.values()].filter((r) => r.kind === kind && !r.deleted && labelled(r)).sort((a, b) => (a.id < b.id ? -1 : a.id > b.id ? 1 : 0));
    const cursor = query.get("cursor") ?? "";
    if (cursor) items = items.filter((r) => r.id > cursor);
    const asked = query.get("limit") ?? "50";
    if (!/^-?[0-9]+$/.test(asked.trim())) return [422, problem(422, "core.invalid", "limit must be a number from 1 to 500.")];
    const limit = Math.max(1, Math.min(Number(asked), 500));
    const page = items.slice(0, limit);
    const next = items.length > limit ? (page[page.length - 1]?.id ?? "") : "";
    return [200, { items: page.map((r) => this.grants.readable(r)), next }];
  }

  #create(kind: string, body: unknown, dryRun: boolean, key: string): [number, unknown] {
    const name = this.manifest.name;
    if (!isObject(body) || !isObject(body["spec"])) return [422, problem(422, "core.invalid", "A new resource needs its settings as spec.")];
    if (!this.grants.permits("create", kind)) return [403, problem(403, "core.forbidden", `${name} may not create a ${kind}.`)];
    const rid = typeof body["id"] === "string" ? body["id"] : "";
    const existing = rid ? this.objects.get(rid) : undefined;
    if (existing && !existing.deleted) return [409, problem(409, "core.already_exists", `${rid} already exists.`)];
    const spec = body["spec"] as JSONObject;
    const defaults = this.#defaults.get(kind);
    const change: ResourceChange = {
      op: "create", kind, id: rid || this.#next((kind.split(".").pop() ?? kind).replaceAll("_", "") + "_test"),
      after: this.grants.writes(kind).whole || !defaults ? spec : mergeDefaults(spec, defaults),
      scope: { level: "server" }, labels: isObject(body["labels"]) ? (body["labels"] as Record<string, string>) : {}, source: { type: "request" },
    };
    return this.#answer(change, dryRun, key, secretValues(body["secrets"]));
  }

  #update(kind: string, rid: string, body: unknown, dryRun: boolean, key: string): [number, unknown] {
    if (!isObject(body) || !isObject(body["spec"])) return [422, problem(422, "core.invalid", "New settings need the whole spec.")];
    const r = this.#find(kind, rid, "update");
    if (body["revision"] && body["revision"] !== r.revision) {
      return [409, problem(409, "core.conflict", `The ${kind} ${rid} was changed by someone else. Reload it and try again.`)];
    }
    const labels = isObject(body["labels"]) ? (body["labels"] as Record<string, string>) : undefined;
    const change: ResourceChange = {
      op: "update", kind, id: rid, scope: r.scope, revision: r.revision, before: r.spec, after: body["spec"] as JSONObject,
      labels: labels ?? r.labels ?? {}, labelsBefore: r.labels ?? {}, source: { type: "request" },
    };
    return this.#answer(change, dryRun, key, secretValues(body["secrets"]));
  }
}

/** The values a change brings for secret fields, by field. */
function secretValues(v: unknown): Record<string, string> {
  if (!isObject(v)) return {};
  return Object.fromEntries(Object.entries(v).map(([k, x]) => [k, String(x)]));
}

/**
 * Names the secret holding a field's value as a change set set it, as the
 * panel names them: <resource ID>/<field>.<change set ID>, with the field's
 * capitals as a hyphen and the letter.
 */
function secretRef(id: string, path: string, cs: string): string {
  return `${id}/${path.replace(/[A-Z]/g, (c) => "-" + c.toLowerCase())}.${cs}`;
}

function pathValue(doc: Doc, path: string): unknown {
  let at: unknown = doc;
  for (const name of path.split(".")) {
    if (!isObject(at)) return undefined;
    at = at[name];
  }
  return at;
}

/** Sets the value at a dotted path of an object, making the objects on the way. */
function setPath(doc: Doc, path: string, v: unknown): void {
  const names = path.split(".");
  let at = doc;
  for (const name of names.slice(0, -1)) {
    if (!isObject(at[name])) at[name] = {};
    at = at[name] as Doc;
  }
  at[names[names.length - 1] ?? ""] = v;
}

/** Reports whether a document holds a secret's reference as one of its values. */
function holdsRef(doc: unknown, ref: string): boolean {
  if (typeof doc === "string") return doc === ref;
  if (Array.isArray(doc)) return doc.some((x) => holdsRef(x, ref));
  if (isObject(doc)) return Object.values(doc).some((x) => holdsRef(x, ref));
  return false;
}

/** Carries out one step of a plan, as the panel's agent does. */
function run(s: Step): { result?: { changed: boolean }; output?: JSONValue } {
  const input = s.input ?? {};
  const path = typeof input["path"] === "string" ? input["path"] : "";
  switch (s.op) {
    case "WriteFile": {
      const data = Buffer.from(typeof input["content"] === "string" ? input["content"] : "", "base64");
      const changed = !existsSync(path) || !readFileSync(path).equals(data);
      writeFileSync(path, data);
      chmodSync(path, parseInt(typeof input["mode"] === "string" ? input["mode"] : "0644", 8));
      return { result: { changed } };
    }
    case "EnsureDir": {
      const changed = !existsSync(path) || !lstatSync(path).isDirectory();
      if (input["parents"]) mkdirSync(path, { recursive: true });
      else if (changed) mkdirSync(path);
      return { result: { changed } };
    }
    case "RemovePath": {
      let st;
      try {
        st = lstatSync(path);
      } catch {
        return { result: { changed: false } };
      }
      if (!st.isDirectory()) unlinkSync(path);
      else if (input["recursive"]) rmSync(path, { recursive: true });
      else rmdirSync(path);
      return { result: { changed: true } };
    }
    case "ReadFile":
      return { output: { content: readFileSync(path).toString("base64") } };
    case "StatPath":
      try {
        return { output: { exists: true, info: info(path) } };
      } catch {
        return { output: { exists: false } };
      }
    default:
      return { output: { entries: readdirSync(path).sort().map((n) => info(join(path, n))) } };
  }
}

function info(path: string): JSONObject {
  const st = lstatSync(path);
  const out: JSONObject = {
    path, mode: st.mode & 0o7777, owner: "", group: "", uid: st.uid, gid: st.gid, size: st.size,
    modTime: st.mtime.toISOString().replace(/\.\d+Z$/, "Z"),
  };
  if (st.isSymbolicLink()) out["target"] = readlinkSync(path);
  return out;
}
