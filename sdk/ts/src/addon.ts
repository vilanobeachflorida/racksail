/**
 * Serves the add-on protocol on a Unix socket: health, hooks of every kind,
 * the methods of capabilities, the plans and applies of kinds, and routes
 * and screens.
 */
import { existsSync, unlinkSync } from "node:fs";
import { createServer, type IncomingMessage, type Server, type ServerResponse } from "node:http";
import { connectPanel, NoPanelError, type Panel } from "./panel.ts";
import { dumpYAML } from "./yaml.ts";

/** A JSON object, as the protocol carries them. */
export type JSONObject = Record<string, any>;

/** The hook API versions this SDK speaks, newest first. */
export const apiVersions = ["v1"] as const;

const maxCall = 8 << 20;

/** An error the panel shows as the add-on's answer. */
export class AddonError extends Error {
  status: number;
  code: string;
  constructor(detail: string, status = 502, code = "addon.failed") {
    super(detail);
    this.status = status;
    this.code = code;
  }
}

/** Something the add-on depends on didn't work. */
export function failed(detail: string): AddonError {
  return new AddonError(detail, 502, "addon.failed");
}

/** Settings or input that can't work. */
export function invalid(detail: string): AddonError {
  return new AddonError(detail, 422, "addon.invalid");
}

/** A validate hook's refusal, with the reason shown to the person making the change. */
export class Denied extends Error {}

/** Returns a validate hook's refusal, to throw. */
export function deny(reason: string): Denied {
  return new Denied(reason);
}

/** Reports whether a point is one a declared point covers, where * stands for one part. */
export function matchPoint(declared: string, point: string): boolean {
  const want = declared.split(".");
  const got = point.split(".");
  return want.length === got.length && want.every((w, i) => w === "*" || w === got[i]);
}

/** A hook call: the point, who makes the change, and what the add-on may read of it. */
export class HookCall {
  point: string;
  actor: JSONObject | undefined;
  changeSet: JSONObject | undefined;
  data: any;
  /** The changes the point is about. */
  changes: JSONObject[];
  /** The change a validate hook judges. */
  change: JSONObject | undefined;
  service: string;
  config: JSONObject;

  constructor(body: JSONObject) {
    this.point = body["point"] ?? "";
    this.actor = body["actor"];
    this.changeSet = body["changeSet"];
    this.data = body["data"];
    const all: JSONObject[] = this.changeSet?.["changes"] ?? [];
    this.changes = ((body["changes"] ?? []) as number[]).flatMap((i) => (all[i] ? [all[i]] : []));
    const index = body["change"];
    this.change = typeof index === "number" ? all[index] : undefined;
    this.service = body["config"]?.["service"] ?? "";
    this.config = body["config"]?.["config"] ?? {};
  }

  /** Adds a change to the change set, from a modify hook. */
  add(change: JSONObject): void {
    if (this.changeSet) (this.changeSet["changes"] ??= []).push(change);
  }

  /** Adds an effect to the change set, from a modify hook. */
  addEffect(effect: JSONObject): void {
    if (this.changeSet) (this.changeSet["effects"] ??= []).push(effect);
  }
}

/** Options of a hook. */
export interface HookOptions {
  priority?: number;
  deadlineMs?: number;
  failureMode?: "allow" | "block";
  security?: boolean;
}

/** A request for a route or a screen, with who asks. */
export interface AddonRequest {
  method: string;
  path: string;
  query: URLSearchParams;
  params: Record<string, string>;
  actor: JSONObject | undefined;
  requestId: string;
  frameBase: string;
  nonce: string;
  body: Buffer;
}

/** What a route or a screen answers: JSON, or a status, a body and its type. */
export type AddonResponse = unknown | { status: number; body: string | Buffer; contentType?: string };

type Hook = { decl: JSONObject; fn: (call: HookCall) => unknown };
type Method = (settings: JSONObject, input: JSONObject) => unknown;
type Route = { decl: JSONObject; fn: (req: AddonRequest) => unknown };

const levels = ["observe", "validate", "modify", "system"];

/** A DNS provider, as provideDNS takes it. */
export interface DNSProvider {
  zones(): Promise<string[]> | string[];
  records(zone: string): Promise<JSONObject[]> | JSONObject[];
  setRecords(zone: string, set: JSONObject): Promise<void> | void;
}

/**
 * An add-on: its manifest, and what it answers on its socket. Each
 * registration adds itself to the manifest with the hook level it needs.
 */
export class Addon {
  /** The panel's API, as the add-on; run connects it from the environment. */
  panel: Panel | undefined;
  /** Says whether the add-on can take calls, for its health. */
  check: (() => Promise<void> | void) | undefined;
  #manifest: JSONObject;
  #hooks: Hook[] = [];
  #provides = new Map<string, Map<string, Method>>();
  #kinds = new Map<string, { decl: JSONObject; plan: (c: JSONObject) => unknown; apply: (c: JSONObject) => unknown }>();
  #routes: Route[] = [];
  #screens: ((req: AddonRequest) => unknown) | undefined;
  #pending = new Set<Promise<void>>();

  constructor(manifest: JSONObject) {
    this.#manifest = { format: 1, apiVersions: [...apiVersions], ...manifest };
  }

  #hook(kind: string, point: string, fn: (call: HookCall) => unknown, opts: HookOptions = {}): void {
    const decl: JSONObject = { point, kind };
    if (opts.priority) decl["priority"] = opts.priority;
    if (opts.deadlineMs) decl["deadline"] = opts.deadlineMs % 1000 === 0 ? `${opts.deadlineMs / 1000}s` : `${opts.deadlineMs}ms`;
    if (opts.failureMode) decl["failureMode"] = opts.failureMode;
    if (opts.security) decl["security"] = true;
    this.#hooks.push({ decl, fn });
  }

  /** Registers a validate hook: it returns to allow the change, and throws deny(reason) to refuse it. */
  validate(point: string, fn: (call: HookCall) => unknown, opts?: HookOptions): void {
    this.#hook("validate", point, fn, opts);
  }

  /** Registers a modify hook, which changes call.changes in place or adds with call.add. */
  modify(point: string, fn: (call: HookCall) => unknown, opts?: HookOptions): void {
    this.#hook("modify", point, fn, opts);
  }

  /** Registers an observe hook, which the add-on answers at once and runs in the background. */
  observe(point: string, fn: (call: HookCall) => unknown, opts?: HookOptions): void {
    this.#hook("observe", point, fn, opts);
  }

  /** Registers a system hook, which patches call.config in place. */
  system(point: string, fn: (call: HookCall) => unknown): void {
    this.#hook("system", point, fn);
  }

  /** Registers a method of a capability, called with the settings an admin saved and what it takes. */
  provide(capability: string, method: string, fn: Method): void {
    if (!this.#provides.has(capability)) this.#provides.set(capability, new Map());
    this.#provides.get(capability)?.set(method, fn);
  }

  /** Provides dns: open returns the provider for the settings an admin saved. */
  provideDNS(open: (settings: JSONObject) => DNSProvider | Promise<DNSProvider>): void {
    this.provide("dns", "zones", async (s) => ({ zones: await (await open(s)).zones() }));
    this.provide("dns", "records", async (s, i) => ({ records: await (await open(s)).records(i["zone"]) }));
    this.provide("dns", "set-records", async (s, i) => {
      await (await open(s)).setRecords(i["zone"], i["set"]);
      return {};
    });
  }

  /** Adds a kind: plan returns a resource's plan, and apply what applying it gave. */
  kind(decl: JSONObject, plan: (call: JSONObject) => unknown, apply: (call: JSONObject) => unknown): void {
    this.#kinds.set(decl["name"], { decl: { ...decl }, plan, apply });
  }

  /** Registers an API route, where {name} stands for one part of the path. */
  route(method: string, path: string, fn: (req: AddonRequest) => unknown, summary = ""): void {
    const decl: JSONObject = { method: method.toUpperCase(), path };
    if (summary) decl["summary"] = summary;
    this.#routes.push({ decl, fn });
  }

  /** Registers what serves the add-on's screens. */
  screens(fn: (req: AddonRequest) => unknown): void {
    this.#screens = fn;
  }

  /** Returns the manifest with what the add-on registered. */
  manifest(): JSONObject {
    const m: JSONObject = structuredClone(this.#manifest);
    if (this.#hooks.length) m["hooks"] = this.#hooks.map((h) => h.decl);
    if (this.#provides.size) m["provides"] = [...new Set([...(m["provides"] ?? []), ...this.#provides.keys()])].sort();
    const used = new Set(this.#hooks.map((h) => h.decl["kind"]));
    if (this.#kinds.size) used.add("system");
    if (used.size) {
      const perms: JSONObject = (m["permissions"] ??= {});
      const had: string[] = perms["hooks"] ?? [];
      perms["hooks"] = levels.filter((lv) => used.has(lv) || had.includes(lv));
    }
    if (this.#routes.length) m["routes"] = this.#routes.map((r) => r.decl);
    if (this.#kinds.size) m["kinds"] = [...this.#kinds.values()].map((k) => k.decl);
    const order = ["format", "id", "name", "version", "license", "source", "author", "description", "apiVersions",
      "hooks", "provides", "permissions", "ui", "routes", "kinds"];
    const out: JSONObject = {};
    for (const k of [...order, ...Object.keys(m)]) if (k in m && !(k in out)) out[k] = m[k];
    if (out["permissions"]) {
      const p = out["permissions"];
      const sorted: JSONObject = {};
      for (const k of ["hooks", "read", "write", "secrets", "network", "resources", "override", ...Object.keys(p)]) {
        if (k in p && !(k in sorted)) sorted[k] = p[k];
      }
      out["permissions"] = sorted;
    }
    return out;
  }

  /** Returns the manifest as addon.yaml. */
  manifestYAML(): string {
    return dumpYAML(this.manifest());
  }

  /** Returns the problems the panel would find with the manifest. */
  validateManifest(): string[] {
    const m = this.manifest();
    const problems: string[] = [];
    if (!/^[a-z0-9][a-z0-9-]{1,62}$/.test(m["id"] ?? "")) problems.push("the id must be lowercase letters, digits and hyphens");
    if (!/^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?$/.test(m["version"] ?? "")) {
      problems.push("the version must be semantic, such as 1.0.0");
    }
    for (const key of ["name", "license", "source", "author", "description"]) {
      if (!String(m[key] ?? "").trim()) problems.push(`the manifest needs ${key}`);
    }
    if (!((m["apiVersions"] ?? []) as string[]).some((v) => (apiVersions as readonly string[]).includes(v))) {
      problems.push("the manifest shares no hook API version with the SDK");
    }
    for (const h of (m["hooks"] ?? []) as JSONObject[]) {
      if (!/^[a-z][a-z0-9-]*(\.[a-z0-9*][a-z0-9_*-]*)+$/.test(h["point"])) problems.push(`the hook point ${h["point"]} isn't a point's name`);
      if (h["kind"] === "system" && h["point"].includes("*")) problems.push(`the system hook at ${h["point"]} names one point, without *`);
    }
    return problems;
  }

  /** Waits for observe hooks still at work. */
  async wait(): Promise<void> {
    while (this.#pending.size) await Promise.allSettled([...this.#pending]);
  }

  async #answerHook(point: string, body: JSONObject): Promise<[number, unknown]> {
    const kind = body["kind"] ?? "";
    const hooks = this.#hooks.filter((h) => h.decl["kind"] === kind && matchPoint(h.decl["point"], point));
    if (!hooks.length) return [404, { title: `No ${kind} hook at ${point}`, status: 404 }];
    const call = new HookCall(body);
    if (kind === "observe") {
      for (const h of hooks) {
        const p: Promise<void> = Promise.resolve()
          .then(() => h.fn(call))
          .then(
            () => undefined,
            (e: unknown) => console.error(`an observe hook at ${point} failed:`, e),
          )
          .finally(() => this.#pending.delete(p));
        this.#pending.add(p);
      }
      return [200, {}];
    }
    for (const h of hooks) {
      try {
        await h.fn(call);
      } catch (e) {
        if (kind === "validate" && e instanceof Denied) return [200, { deny: true, reason: e.message }];
        throw e;
      }
    }
    if (kind === "system") return [200, { config: call.config }];
    if (kind === "modify") return [200, { changeSet: call.changeSet }];
    return [200, {}];
  }

  /** Finds the route for a request, with the parts of its path by name. */
  findRoute(method: string, path: string): { fn: (req: AddonRequest) => unknown; params: Record<string, string> } | undefined {
    for (const r of this.#routes) {
      if (r.decl["method"] !== method) continue;
      const want = String(r.decl["path"]).replace(/^\/|\/$/g, "").split("/");
      const got = path.replace(/^\/|\/$/g, "").split("/");
      if (want.length !== got.length) continue;
      const params: Record<string, string> = {};
      const ok = want.every((w, i) => {
        const g = got[i] ?? "";
        if (w.startsWith("{") && w.endsWith("}") && g) {
          params[w.slice(1, -1)] = decodeURIComponent(g);
          return true;
        }
        return w === g;
      });
      if (ok) return { fn: r.fn, params };
    }
    return undefined;
  }

  async #serve(req: IncomingMessage, res: ServerResponse): Promise<void> {
    const url = new URL(req.url ?? "/", "http://addon");
    const parts = url.pathname.replace(/^\/+|\/+$/g, "").split("/");
    const method = req.method ?? "GET";
    const send = (status: number, body: unknown, contentType = "application/json") => {
      const raw = Buffer.isBuffer(body) ? body : Buffer.from(typeof body === "string" && contentType !== "application/json" ? body : JSON.stringify(body));
      if (status >= 400 && contentType === "application/json") contentType = "application/problem+json";
      res.writeHead(status, { "Content-Type": contentType, "Content-Length": raw.length });
      res.end(raw);
    };
    const reply = (out: unknown) => {
      if (out && typeof out === "object" && "status" in out && "body" in out) {
        const o = out as { status: number; body: string | Buffer; contentType?: string };
        return send(o.status, o.body, o.contentType ?? "text/plain; charset=utf-8");
      }
      return send(200, out ?? {});
    };
    try {
      const raw = await readBody(req);
      const json = (): JSONObject => {
        try {
          return raw.length ? JSON.parse(raw.toString("utf8")) : {};
        } catch (e) {
          throw invalid(`the call isn't JSON: ${(e as Error).message}`);
        }
      };
      if (method === "GET" && url.pathname === "/health") {
        let status = "ok";
        if (this.check) {
          try {
            await this.check();
          } catch {
            status = "degraded";
          }
        }
        return send(200, { status, version: this.#manifest["version"] ?? "", apiVersion: apiVersions[0] });
      }
      if (method === "POST" && parts.length === 2 && parts[0] === "hooks") {
        const [status, body] = await this.#answerHook(decodeURIComponent(parts[1] ?? ""), json());
        return send(status, body);
      }
      if (method === "POST" && parts.length === 3 && parts[0] === "provide") {
        const fn = this.#provides.get(parts[1] ?? "")?.get(parts[2] ?? "");
        if (!fn) return send(404, { title: `The add-on doesn't provide ${parts[1]} ${parts[2]}`, status: 404 });
        const call: JSONObject = json()["input"] ?? {};
        return send(200, (await fn(call["settings"] ?? {}, call["input"] ?? {})) ?? {});
      }
      if (method === "POST" && parts.length === 3 && parts[0] === "kinds") {
        const k = this.#kinds.get(parts[1] ?? "");
        if (!k || (parts[2] !== "plan" && parts[2] !== "apply")) return send(404, { title: `The add-on doesn't add ${parts[1]}`, status: 404 });
        return send(200, (await (parts[2] === "plan" ? k.plan : k.apply)(json())) ?? {});
      }
      const rest = "/" + parts.slice(1).join("/");
      const request = (params: Record<string, string>): AddonRequest => {
        const actor = req.headers["racksail-actor"];
        return {
          method, path: rest, query: url.searchParams, params, body: raw,
          actor: typeof actor === "string" ? JSON.parse(actor) : undefined,
          requestId: String(req.headers["racksail-request-id"] ?? ""),
          frameBase: String(req.headers["racksail-frame-base"] ?? ""),
          nonce: String(req.headers["racksail-nonce"] ?? ""),
        };
      };
      if (parts[0] === "routes") {
        const found = this.findRoute(method, rest);
        if (!found) return send(404, { title: "No such route", status: 404 });
        return reply(await found.fn(request(found.params)));
      }
      if (method === "GET" && parts[0] === "ui" && this.#screens) return reply(await this.#screens(request({})));
      return send(404, { title: "Not found", status: 404 });
    } catch (e) {
      if (e instanceof AddonError) return send(e.status, { title: e.message, status: e.status, detail: e.message, code: e.code });
      const detail = e instanceof Error ? e.message : String(e);
      console.error(`answering ${method} ${url.pathname}:`, e);
      return send(502, { title: detail, status: 502, detail, code: "addon.failed" });
    }
  }

  /** Returns an HTTP server that serves the add-on. */
  server(): Server {
    return createServer((req, res) => void this.#serve(req, res));
  }

  /** Serves the add-on on the socket systemd passed, or the one path names. */
  async listen(path = ""): Promise<Server> {
    const server = this.server();
    if (process.env["LISTEN_FDS"] === "1" && process.env["LISTEN_PID"] === String(process.pid)) {
      await new Promise<void>((resolve) => server.listen({ fd: 3 }, resolve));
      return server;
    }
    if (!path) throw new Error("systemd passed no socket; name one with --socket");
    if (existsSync(path)) unlinkSync(path);
    await new Promise<void>((resolve) => server.listen(path, resolve));
    return server;
  }

  /** The add-on program's main: "manifest" prints its addon.yaml; otherwise it serves until told to stop. */
  async run(argv: string[] = process.argv.slice(2)): Promise<void> {
    let socket = "";
    const rest: string[] = [];
    for (let i = 0; i < argv.length; i++) {
      const a = argv[i] ?? "";
      if (a === "--socket" || a === "-socket") socket = argv[++i] ?? "";
      else if (a.startsWith("--socket=")) socket = a.slice("--socket=".length);
      else rest.push(a);
    }
    if (rest[0] === "manifest") {
      process.stdout.write(this.manifestYAML());
      return;
    }
    if (rest.length) throw new Error(`unknown command ${JSON.stringify(rest[0])}`);
    const problems = this.validateManifest();
    if (problems.length) throw new Error("the manifest can't be used: " + problems.join("; "));
    if (!this.panel) {
      try {
        this.panel = connectPanel();
      } catch (e) {
        if (!(e instanceof NoPanelError)) throw e;
      }
    }
    const server = await this.listen(socket);
    await new Promise<void>((resolve) => {
      const stop = () => server.close(() => resolve());
      process.once("SIGTERM", stop);
      process.once("SIGINT", stop);
    });
    await this.wait();
  }
}

async function readBody(req: IncomingMessage): Promise<Buffer> {
  const chunks: Buffer[] = [];
  let size = 0;
  for await (const chunk of req) {
    size += (chunk as Buffer).length;
    if (size > maxCall) throw invalid("the call is too large");
    chunks.push(chunk as Buffer);
  }
  return Buffer.concat(chunks);
}

/** Returns a provider's settings, refusing settings it doesn't know. */
export function decodeSettings(settings: JSONObject, known: string[]): JSONObject {
  const unknown = Object.keys(settings).filter((k) => !known.includes(k)).sort();
  if (unknown.length) throw invalid(`the settings have ${unknown.join(", ")}, which the add-on doesn't know`);
  return settings;
}
