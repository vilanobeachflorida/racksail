/**
 * Calls the panel's API as the add-on, over the panel's socket, with the
 * token the panel gave it, which its permissions limit.
 */
import { readFileSync } from "node:fs";
import { request } from "node:http";
import { join } from "node:path";
import type { ChangeSet, JSONObject, JSONValue, Problem, Scope } from "./protocol.ts";
import { isObject } from "./protocol.ts";

/** The environment variable naming the panel's socket. */
export const envPanelSocket = "RACKSAIL_PANEL_SOCKET";

/** The environment names no panel socket, as when the add-on runs by hand. */
export class NoPanelError extends Error {}

/** An error the panel's API answered with, as a problem. */
export class APIError extends Error {
  readonly status: number;
  readonly code: string;
  readonly problem: Problem;
  constructor(status: number, problem: Problem) {
    super(problem.detail || problem.title || `the panel answered ${status}`);
    this.status = status;
    this.problem = problem;
    this.code = problem.code;
  }
}

/** A resource as the panel's API answers it, with the fields the add-on may read; S is the shape of its settings. */
export interface Resource<S = JSONObject> {
  id: string;
  kind: string;
  scope: Scope;
  server?: string;
  labels?: Record<string, string>;
  generation: number;
  revision: number;
  spec: S;
  status?: JSONObject;
  createdAt: string;
  updatedAt: string;
  deletedAt?: string;
}

/** A page of resources, and the cursor of the next page when there is one. */
export interface ResourceList<S = JSONObject> {
  items: Resource<S>[];
  next?: string;
}

/** What narrows a list of resources. */
export interface ListOptions {
  /** The owner, as server, reseller:<id> or account:<id>. */
  scope?: string;
  /** Label selectors, such as env=prod or env. */
  labels?: string[];
  /** The phase resources are in, such as Ready. */
  phase?: string;
  /** Text the resources' indexed fields contain. */
  query?: string;
  sort?: string;
  cursor?: string;
  limit?: number;
}

/** A resource to create. */
export interface NewResource<S = JSONObject> {
  id?: string;
  spec: S;
  labels?: Record<string, string>;
  /** Secrets kept with the resource, by name. */
  secrets?: Record<string, string>;
  server?: string;
}

/** New settings of a resource: the whole spec, which replaces the old one. */
export interface Update<S = JSONObject> {
  spec: S;
  /** New labels; left out, the labels stay as they are. */
  labels?: Record<string, string>;
  /** The revision the change is based on; the panel refuses it once someone else changed the resource. */
  revision?: number;
  secrets?: Record<string, string>;
}

/** How a change is made: as a preview only, and with an idempotency key, so a retry gets the first answer. */
export interface ChangeOptions {
  dryRun?: boolean;
  idempotencyKey?: string;
}

/** A client of the panel's API, as the add-on. */
export class Panel {
  readonly socketPath: string;
  readonly token: string;
  #paths = new Map<string, string>();

  constructor(socketPath: string, token: string) {
    this.socketPath = socketPath;
    this.token = token;
  }

  /** Calls the API and returns what it answered, decoded from JSON as T. */
  do<T = JSONValue>(method: string, path: string, body?: unknown, extra: Record<string, string> = {}): Promise<T> {
    return new Promise((resolve, reject) => {
      const data = body === undefined ? undefined : Buffer.from(JSON.stringify(body));
      const req = request(
        {
          socketPath: this.socketPath, method, path, timeout: 30_000,
          headers: {
            Authorization: "Bearer " + this.token, Accept: "application/json",
            ...(data ? { "Content-Type": "application/json", "Content-Length": data.length } : {}),
            ...extra,
          },
        },
        (res) => {
          const chunks: Buffer[] = [];
          res.on("data", (c: Buffer) => chunks.push(c));
          res.on("error", reject);
          res.on("end", () => {
            const status = res.statusCode ?? 500;
            const raw = Buffer.concat(chunks).toString("utf8");
            let out: unknown;
            try {
              out = raw ? JSON.parse(raw) : undefined;
            } catch {
              out = undefined;
            }
            if (status >= 400) reject(new APIError(status, problemOf(status, out)));
            else if (out === undefined && raw) reject(new Error(`the panel's answer to ${method} ${path} isn't JSON`));
            else resolve(out as T);
          });
        },
      );
      req.on("timeout", () => req.destroy(new Error(`the panel didn't answer ${method} ${path} in time`)));
      req.on("error", reject);
      req.end(data);
    });
  }

  async #kindPath(kind: string): Promise<string> {
    let path = this.#paths.get(kind);
    if (!path) {
      const desc = await this.do<{ path?: string }>("GET", "/api/v1/kinds/" + encodeURIComponent(kind));
      if (!desc.path) throw new Error(`the panel doesn't say where the operations of ${kind} are`);
      path = desc.path;
      this.#paths.set(kind, path);
    }
    return path;
  }

  static #change(path: string, opts: ChangeOptions): [string, Record<string, string>] {
    const p = opts.dryRun ? path + (path.includes("?") ? "&" : "?") + "dryRun=true" : path;
    return [p, opts.idempotencyKey ? { "Idempotency-Key": opts.idempotencyKey } : {}];
  }

  /** Returns a page of a kind's resources the add-on may read. */
  async list<S = JSONObject>(kind: string, opts: ListOptions = {}): Promise<ResourceList<S>> {
    const q = new URLSearchParams();
    for (const [key, value] of [["scope", opts.scope], ["phase", opts.phase], ["q", opts.query], ["sort", opts.sort], ["cursor", opts.cursor]]) {
      if (key && value) q.set(key, value);
    }
    for (const l of opts.labels ?? []) q.append("label", l);
    if (opts.limit) q.set("limit", String(opts.limit));
    const path = await this.#kindPath(kind);
    return this.do<ResourceList<S>>("GET", q.size ? `${path}?${q}` : path);
  }

  /** Returns every resource of a kind the add-on may read, page after page. */
  async all<S = JSONObject>(kind: string, opts: ListOptions = {}): Promise<Resource<S>[]> {
    const items: Resource<S>[] = [];
    let cursor = "";
    do {
      const page = await this.list<S>(kind, cursor ? { ...opts, cursor } : opts);
      items.push(...(page.items ?? []));
      cursor = page.next ?? "";
    } while (cursor);
    return items;
  }

  /** Returns one resource of a kind. */
  async get<S = JSONObject>(kind: string, id: string): Promise<Resource<S>> {
    return this.do<Resource<S>>("GET", `${await this.#kindPath(kind)}/${encodeURIComponent(id)}`);
  }

  /** Returns a resource by its ID alone, whatever its kind. */
  async resource<S = JSONObject>(id: string): Promise<Resource<S>> {
    return this.do<Resource<S>>("GET", "/api/v1/resources/" + encodeURIComponent(id));
  }

  /** Creates a resource and returns the change set. */
  async create<S = JSONObject>(kind: string, resource: NewResource<S>, opts: ChangeOptions = {}): Promise<ChangeSet<S>> {
    const [path, headers] = Panel.#change(await this.#kindPath(kind), opts);
    return this.do<ChangeSet<S>>("POST", path, resource, headers);
  }

  /** Replaces a resource's settings and returns the change set. */
  async update<S = JSONObject>(kind: string, id: string, update: Update<S>, opts: ChangeOptions = {}): Promise<ChangeSet<S>> {
    const [path, headers] = Panel.#change(`${await this.#kindPath(kind)}/${encodeURIComponent(id)}`, opts);
    return this.do<ChangeSet<S>>("PUT", path, update, headers);
  }

  /** Deletes a resource and returns the change set. */
  async delete<S = JSONObject>(kind: string, id: string, opts: ChangeOptions = {}): Promise<ChangeSet<S>> {
    const [path, headers] = Panel.#change(`${await this.#kindPath(kind)}/${encodeURIComponent(id)}`, opts);
    return this.do<ChangeSet<S>>("DELETE", path, undefined, headers);
  }

  /** Runs an action of a resource and returns the change set. */
  async action<S = JSONObject>(kind: string, id: string, action: string, input: JSONValue = {}, opts: ChangeOptions = {}): Promise<ChangeSet<S>> {
    const base = `${await this.#kindPath(kind)}/${encodeURIComponent(id)}/actions/${encodeURIComponent(action)}`;
    const [path, headers] = Panel.#change(base, opts);
    return this.do<ChangeSet<S>>("POST", path, input, headers);
  }

  /** Returns a secret, <owner resource ID>/<name>, of a resource the add-on may read, when it was allowed to read secrets. */
  async secret(ref: string): Promise<string> {
    const out = await this.do<{ value?: string }>("GET", "/secrets/" + ref.split("/").map(encodeURIComponent).join("/"));
    return out.value ?? "";
  }
}

function problemOf(status: number, body: unknown): Problem {
  const p = isObject(body) ? body : {};
  const str = (key: string) => (typeof p[key] === "string" ? p[key] : "");
  const out: Problem = { title: str("title"), status, detail: str("detail"), code: str("code") };
  if (str("type")) out.type = str("type");
  if (str("instance")) out.instance = str("instance");
  if (isObject(p["params"])) out.params = p["params"] as JSONObject;
  if (Array.isArray(p["errors"])) out.errors = p["errors"] as Problem["errors"] & object;
  return out;
}

/** Returns a client from what systemd hands the add-on: the panel's socket, and the token among its credentials. */
export function connectPanel(): Panel {
  const socket = process.env[envPanelSocket];
  if (!socket) throw new NoPanelError(`the environment names no panel socket; systemd sets ${envPanelSocket} for add-ons it starts`);
  const token = readFileSync(join(process.env["CREDENTIALS_DIRECTORY"] ?? "", "token"), "utf8").trim();
  return new Panel(socket, token);
}
