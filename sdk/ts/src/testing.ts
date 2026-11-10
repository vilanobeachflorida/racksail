/**
 * A fake panel for an add-on's tests. FakePanel checks the add-on's
 * manifest as the panel does, serves the add-on on a Unix socket and calls
 * it there with only what its permissions let it read, and serves the API
 * the add-on's panel client calls back, holding those calls to the same
 * permissions.
 */
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { createServer, request, type Server } from "node:http";
import { join } from "node:path";
import { matchPoint, type Addon, type JSONObject } from "./addon.ts";
import { checkSteps, type Step } from "./kinds.ts";
import { Panel } from "./panel.ts";

/** Who the fake panel says makes changes and asks for routes. */
export const actor = { type: "user", id: "user_test", name: "ada", source: "ui" };
const token = "rsa_test_token";

type Scope = JSONObject;
const whole = (s: Scope) => !s["fields"]?.length && !s["labels"] && !s["delete"] && !s["actions"]?.length;

/** What the add-on submitted through its panel client. */
export interface Submitted {
  op: string;
  kind: string;
  id: string;
  action: string;
  spec: unknown;
  labels: unknown;
  dryRun: boolean;
}

/** A panel that calls one add-on, and answers its API calls. */
export class FakePanel {
  addon: Addon;
  manifest: JSONObject;
  dir: string;
  kindDir: string;
  objects = new Map<string, JSONObject>();
  secrets = new Map<string, string>();
  submitted: Submitted[] = [];
  #servers: Server[] = [];
  #serial = 0;
  #perms: JSONObject;
  #previousPanel: Panel | undefined;

  private constructor(addon: Addon) {
    this.addon = addon;
    this.manifest = addon.manifest();
    this.#perms = this.manifest["permissions"] ?? {};
    this.dir = mkdtempSync("/tmp/addontest");
    this.kindDir = join(this.dir, "kinds");
    mkdirSync(this.kindDir);
  }

  /** Starts a fake panel for an add-on, after checking its manifest. */
  static async start(addon: Addon): Promise<FakePanel> {
    const problems = addon.validateManifest();
    if (problems.length) throw new Error("the panel would refuse the manifest: " + problems.join("; "));
    const p = new FakePanel(addon);
    p.#servers.push(await addon.listen(join(p.dir, "addon.sock")));
    const api = createServer((req, res) => {
      const chunks: Buffer[] = [];
      req.on("data", (c: Buffer) => chunks.push(c));
      req.on("end", () => {
        const [status, body] = p.#api(req.method ?? "GET", req.url ?? "/", String(req.headers.authorization ?? ""), Buffer.concat(chunks));
        const raw = Buffer.from(JSON.stringify(body));
        res.writeHead(status, { "Content-Type": status < 400 ? "application/json" : "application/problem+json", "Content-Length": raw.length });
        res.end(raw);
      });
    });
    await new Promise<void>((resolve) => api.listen(join(p.dir, "panel.sock"), resolve));
    p.#servers.push(api);
    // The add-on calls this panel while the test runs, and what it called
    // before once the test is done.
    p.#previousPanel = addon.panel;
    addon.panel = new Panel(join(p.dir, "panel.sock"), token);
    return p;
  }

  /** Stops serving and removes the sockets. */
  async close(): Promise<void> {
    await this.addon.wait();
    await Promise.all(this.#servers.map((s) => new Promise<void>((resolve) => s.close(() => resolve()))));
    this.addon.panel = this.#previousPanel;
    rmSync(this.dir, { recursive: true, force: true });
  }

  #scopes(list: string, kind: string): Scope[] {
    return ((this.#perms[list] ?? []) as Scope[]).filter((s) => s["kind"] === kind);
  }

  #reads(kind: string): { ok: boolean; fields: string[] | undefined; labels: boolean } {
    const scopes = [...this.#scopes("read", kind), ...this.#scopes("write", kind)];
    if (!scopes.length) return { ok: false, fields: [], labels: false };
    if (scopes.some(whole)) return { ok: true, fields: undefined, labels: true };
    return { ok: true, fields: scopes.flatMap((s) => s["fields"] ?? []), labels: scopes.some((s) => s["labels"]) };
  }

  static #project(doc: unknown, fields: string[] | undefined): unknown {
    if (!fields || !doc || typeof doc !== "object") return doc;
    const out: JSONObject = {};
    for (const f of fields) {
      const parts = f.split(".");
      let cur: any = doc;
      for (const p of parts) cur = cur && typeof cur === "object" ? cur[p] : undefined;
      if (cur === undefined) continue;
      let dst = out;
      for (const p of parts.slice(0, -1)) dst = dst[p] ??= {};
      dst[parts[parts.length - 1] ?? ""] = structuredClone(cur);
    }
    return out;
  }

  #filter(change: JSONObject): JSONObject {
    const { ok, fields, labels } = this.#reads(change["kind"] ?? "");
    const out: JSONObject = structuredClone(change);
    if (!ok) return Object.fromEntries(Object.entries(out).filter(([k]) => ["op", "kind", "id", "action", "scope", "source"].includes(k)));
    for (const key of ["before", "after"]) if (key in out) out[key] = FakePanel.#project(out[key], fields);
    delete out["input"];
    if (!labels) {
      delete out["labels"];
      delete out["labelsBefore"];
    }
    return out;
  }

  #declared(kind: string, point: string): void {
    const hooks: JSONObject[] = this.manifest["hooks"] ?? [];
    if (!hooks.some((h) => h["kind"] === kind && matchPoint(h["point"], point))) {
      throw new Error(`the manifest declares no ${kind} hook at ${point}, so the panel would never call it`);
    }
  }

  #raw(method: string, path: string, body?: unknown, headers: Record<string, string> = {}): Promise<{ status: number; body: Buffer }> {
    return new Promise((resolve, reject) => {
      const data = body === undefined ? undefined : Buffer.isBuffer(body) ? body : Buffer.from(JSON.stringify(body));
      const req = request({ socketPath: join(this.dir, "addon.sock"), method, path, headers: { ...headers, ...(data ? { "Content-Type": "application/json", "Content-Length": data.length } : {}) } }, (res) => {
        const chunks: Buffer[] = [];
        res.on("data", (c: Buffer) => chunks.push(c));
        res.on("end", () => resolve({ status: res.statusCode ?? 500, body: Buffer.concat(chunks) }));
      });
      req.on("error", reject);
      req.end(data);
    });
  }

  async #call(path: string, body: unknown): Promise<JSONObject> {
    const res = await this.#raw("POST", path, body);
    const out = res.body.length ? JSON.parse(res.body.toString("utf8")) : {};
    if (res.status >= 400) throw new Error(out["detail"] || out["title"] || `the add-on answered ${res.status}`);
    return out;
  }

  #hook(kind: string, point: string, extra: JSONObject): Promise<JSONObject> {
    return this.#call("/hooks/" + encodeURIComponent(point), { point, kind, actor, ...extra });
  }

  #changeSet(changes: JSONObject[]): JSONObject {
    return { changeSet: { id: "chs_test", changes: changes.map((c) => this.#filter(c)) }, changes: changes.map((_, i) => i) };
  }

  /** Asks the add-on how it is. */
  async health(): Promise<JSONObject> {
    return JSON.parse((await this.#raw("GET", "/health")).body.toString("utf8"));
  }

  /** Runs the validate hook at point on one change; returns whether it refused it, and why. */
  async validate(point: string, change: JSONObject): Promise<{ denied: boolean; reason: string }> {
    this.#declared("validate", point);
    const reply = await this.#hook("validate", point, { changeSet: { id: "chs_test", changes: [this.#filter(change)] }, change: 0 });
    return { denied: Boolean(reply["deny"]), reason: reply["reason"] ?? "" };
  }

  /** Runs the validate hook at a point outside the change pipeline, such as auth.login.validate. */
  async check(point: string, data: unknown): Promise<{ denied: boolean; reason: string }> {
    this.#declared("validate", point);
    const reply = await this.#hook("validate", point, { data });
    return { denied: Boolean(reply["deny"]), reason: reply["reason"] ?? "" };
  }

  /** Runs the modify hook at point; returns the change set, after checking the hook changed only what it may write. */
  async modify(point: string, ...changes: JSONObject[]): Promise<JSONObject> {
    this.#declared("modify", point);
    const sent = changes.map((c) => this.#filter(c));
    const reply = await this.#hook("modify", point, this.#changeSet(changes));
    const got: JSONObject[] = reply["changeSet"]?.["changes"] ?? sent;
    sent.forEach((before, i) => {
      const after = got[i] ?? {};
      const old: JSONObject = before["after"] ?? {};
      const now: JSONObject = after["after"] ?? {};
      if (JSON.stringify(old) === JSON.stringify(now)) return;
      const scopes = this.#scopes("write", after["kind"]);
      if (!scopes.length) throw new Error(`the hook changed a ${after["kind"]}, which its permissions don't let it write`);
      if (scopes.some(whole)) return;
      const fields: string[] = scopes.flatMap((s) => s["fields"] ?? []);
      for (const key of new Set([...Object.keys(old), ...Object.keys(now)])) {
        if (JSON.stringify(old[key]) !== JSON.stringify(now[key]) && !fields.some((f) => f === key || f.startsWith(key + ".") || key.startsWith(f + "."))) {
          throw new Error(`the hook changed ${key} of ${after["kind"]}, which its permissions don't let it write`);
        }
      }
    });
    for (const added of got.slice(sent.length)) {
      if (!this.#scopes("write", added["kind"]).length) throw new Error(`the hook added a change of ${added["kind"]}, which its permissions don't let it write`);
    }
    return reply["changeSet"];
  }

  /** Runs the observe hooks at point and waits for their work. */
  async observe(point: string, ...changes: JSONObject[]): Promise<void> {
    this.#declared("observe", point);
    await this.#hook("observe", point, this.#changeSet(changes));
    await this.addon.wait();
  }

  /** Runs the observe hooks at a point outside the change pipeline, and waits for their work. */
  async notify(point: string, data: unknown): Promise<void> {
    this.#declared("observe", point);
    await this.#hook("observe", point, { data });
    await this.addon.wait();
  }

  /** Runs the system hook at point; returns the patched configuration. */
  async system(point: string, service: string, config: JSONObject): Promise<JSONObject> {
    this.#declared("system", point);
    const reply = await this.#hook("system", point, { config: { service, config } });
    if (!reply["config"]) throw new Error("the hook returned no configuration");
    return reply["config"];
  }

  /** Calls a method of a capability the add-on provides. */
  async provide(capability: string, method: string, settings: JSONObject = {}, input: JSONObject = {}): Promise<JSONObject> {
    if (!(this.manifest["provides"] ?? []).includes(capability)) throw new Error(`the manifest doesn't provide ${capability}, so the panel would never call it`);
    return this.#call(`/provide/${capability}/${method}`, { input: { settings, input } });
  }

  #resource(resource: JSONObject): JSONObject {
    if (!(this.manifest["kinds"] ?? []).some((k: JSONObject) => k["name"] === resource["kind"])) throw new Error(`the manifest adds no kind ${resource["kind"]}`);
    return { scope: { level: "server" }, generation: 1, spec: {}, ...resource };
  }

  /** Asks for the plan of a resource of a kind the add-on adds, and checks its steps as the panel does. */
  async plan(resource: JSONObject, action?: JSONObject): Promise<JSONObject> {
    const plan = await this.#call(`/kinds/${resource["kind"]}/plan`, { resource: this.#resource(resource), dir: this.kindDir, ...(action ? { action } : {}) });
    const problems = checkSteps(this.kindDir, plan["steps"] ?? []);
    if (problems.length) throw new Error("the panel would refuse the plan: " + problems.join("; "));
    return plan;
  }

  /** Plans a resource, carries out the plan's steps in kindDir, and has the add-on apply it. */
  async apply(resource: JSONObject, action?: JSONObject): Promise<{ plan: JSONObject; applied: JSONObject }> {
    const plan = await this.plan(resource, action);
    const results = ((plan["steps"] ?? []) as Step[]).map((s) => ({ step: s, ...run(s) }));
    const applied = await this.#call(`/kinds/${resource["kind"]}/apply`, { resource: this.#resource(resource), dir: this.kindDir, results, ...(action ? { action } : {}) });
    return { plan, applied };
  }

  /** Calls one of the add-on's routes as the panel passes a request on. */
  async request(method: string, path: string, body?: unknown, who: JSONObject | null = actor): Promise<{ status: number; body: Buffer }> {
    const rest = "/" + path.replace(/^\/+/, "");
    if (!this.addon.findRoute(method.toUpperCase(), rest.split("?")[0] ?? "")) throw new Error(`the manifest declares no route ${method} ${rest}`);
    return this.#raw(method.toUpperCase(), "/routes" + rest, body, this.#who(who));
  }

  /** Asks for one of the add-on's screens. */
  async screen(path: string, who: JSONObject | null = actor): Promise<{ status: number; body: Buffer }> {
    return this.#raw("GET", "/ui/" + path.replace(/^\/+/, ""), undefined, this.#who(who));
  }

  #who(who: JSONObject | null): Record<string, string> {
    return { "Racksail-Request-Id": "req_test", ...(who ? { "Racksail-Actor": JSON.stringify(who) } : {}) };
  }

  /** Puts a resource in the fake panel for the add-on to read; returns its ID. */
  put(kind: string, resource: JSONObject): string {
    const r: JSONObject = structuredClone(resource);
    if (!r["id"]) r["id"] = `${(kind.split(".").pop() ?? kind).replaceAll("_", "")}_test${String(++this.#serial).padStart(4, "0")}`;
    r["kind"] = kind;
    r["scope"] ??= { level: "server" };
    r["spec"] ??= {};
    r["revision"] = (r["revision"] ?? 0) + 1;
    this.objects.set(r["id"], r);
    return r["id"];
  }

  /** Keeps a secret, <owner resource ID>/<name>, for the add-on to read. */
  putSecret(ref: string, value: string): void {
    this.secrets.set(ref, value);
  }

  #readable(r: JSONObject): JSONObject {
    const { fields, labels } = this.#reads(r["kind"]);
    const out: JSONObject = structuredClone(r);
    out["spec"] = FakePanel.#project(out["spec"], fields);
    if (!labels) delete out["labels"];
    return out;
  }

  #api(method: string, rawURL: string, auth: string, raw: Buffer): [number, unknown] {
    const problem = (status: number, code: string, detail: string): [number, unknown] => [status, { status, code, title: detail, detail }];
    if (auth !== "Bearer " + token) return problem(401, "auth.unauthenticated", "The token isn't the add-on's.");
    const url = new URL(rawURL, "http://panel");
    const parts = url.pathname.replace(/^\/+|\/+$/g, "").split("/").map(decodeURIComponent);
    const dryRun = url.searchParams.get("dryRun") === "true";
    if (parts[0] === "secrets") {
      const ref = parts.slice(1).join("/");
      const owner = this.objects.get(ref.split("/")[0] ?? "");
      if (!this.#perms["secrets"]) return problem(403, "addons.no_secrets", "The add-on wasn't allowed to read secrets.");
      if (!owner || !this.#reads(owner["kind"]).ok || !this.secrets.has(ref)) return problem(404, "not_found", `There is no ${ref}.`);
      return [200, { ref, value: this.secrets.get(ref) }];
    }
    if (parts.slice(0, 3).join("/") !== "api/v1/kinds" || parts.length < 4) return problem(404, "not_found", "No such operation.");
    const kind = parts[3] ?? "";
    if (parts.length === 4 && method === "GET") return [200, { name: kind, path: `/api/v1/kinds/${kind}/resources` }];
    const readable = this.#reads(kind).ok;
    const writes = this.#scopes("write", kind);
    const id = parts[5] ?? "";
    if (method === "GET" && parts.length === 5) {
      if (!readable) return problem(403, "auth.forbidden", `The add-on may not read ${kind}.`);
      return [200, { items: [...this.objects.values()].filter((r) => r["kind"] === kind).map((r) => this.#readable(r)), next: "" }];
    }
    if (method === "GET" && parts.length === 6) {
      const r = this.objects.get(id);
      if (!readable || !r || r["kind"] !== kind) return problem(404, "not_found", `There is no ${id}.`);
      return [200, this.#readable(r)];
    }
    if (!writes.length) return problem(403, "auth.forbidden", `The add-on may not change ${kind}.`);
    const body: JSONObject = raw.length ? JSON.parse(raw.toString("utf8")) : {};
    let op = ({ POST: "create", PUT: "update", DELETE: "delete" } as Record<string, string>)[method] ?? "";
    let action = "";
    if (parts.length === 8 && parts[6] === "actions") {
      op = "action";
      action = parts[7] ?? "";
      if (!writes.some((s) => whole(s) || (s["actions"] ?? []).includes(action))) return problem(403, "addons.action_denied", `The add-on may not run ${action} of ${kind}.`);
    }
    if (op === "delete" && !writes.some((s) => whole(s) || s["delete"])) return problem(403, "addons.delete_denied", `The add-on may not delete a ${kind}.`);
    this.submitted.push({ op, kind, id: id || body["id"] || "", action, spec: body["spec"], labels: body["labels"], dryRun });
    let target = id;
    if (!dryRun) {
      if (op === "create") target = this.put(kind, { id: body["id"] ?? "", spec: body["spec"] ?? {}, labels: body["labels"] ?? {} });
      else if (op === "update" && this.objects.has(id)) {
        const merged: JSONObject = { ...this.objects.get(id) };
        if (body["spec"]) merged["spec"] = { ...merged["spec"], ...body["spec"] };
        if (body["labels"]) merged["labels"] = body["labels"];
        this.put(kind, merged);
      } else if (op === "delete") this.objects.delete(id);
    }
    return [200, { id: "chs_test", changes: [{ op, kind, id: target, action }] }];
  }
}

/** Carries out one step of a plan, as the panel's agent does. */
function run(s: Step): JSONObject {
  const path = String(s.input["path"] ?? "");
  switch (s.op) {
    case "WriteFile": {
      const data = Buffer.from(String(s.input["content"] ?? ""), "base64");
      const changed = !existsSync(path) || !readFileSync(path).equals(data);
      writeFileSync(path, data);
      chmodSync(path, parseInt(String(s.input["mode"] ?? "0644"), 8));
      return { result: { changed } };
    }
    case "EnsureDir": {
      const changed = !existsSync(path);
      mkdirSync(path, { recursive: Boolean(s.input["parents"]) || !changed });
      return { result: { changed } };
    }
    case "RemovePath": {
      const changed = existsSync(path);
      rmSync(path, { recursive: Boolean(s.input["recursive"]), force: true });
      return { result: { changed } };
    }
    case "ReadFile":
      return { output: { content: readFileSync(path).toString("base64") } };
    case "StatPath":
      return { output: { exists: existsSync(path) } };
    default:
      return { output: { entries: readdirSync(path).sort().map((name) => ({ path: join(path, name) })) } };
  }
}
