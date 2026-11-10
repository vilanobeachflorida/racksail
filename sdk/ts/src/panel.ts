/**
 * Calls the panel's API as the add-on, over the panel's socket, with the
 * token the panel gave it, which its permissions limit.
 */
import { readFileSync } from "node:fs";
import { request } from "node:http";
import { join } from "node:path";

/** The environment variable naming the panel's socket. */
export const envPanelSocket = "RACKSAIL_PANEL_SOCKET";

/** The environment names no panel socket, as when the add-on runs by hand. */
export class NoPanelError extends Error {}

/** An error the panel's API answered with, as a problem. */
export class APIError extends Error {
  status: number;
  code: string;
  problem: Record<string, any>;
  constructor(status: number, problem: Record<string, any>) {
    super(problem["detail"] || problem["title"] || `the panel answered ${status}`);
    this.status = status;
    this.problem = problem;
    this.code = problem["code"] ?? "";
  }
}

/** How a change is made: as a preview only, and with an idempotency key. */
export interface ChangeOptions {
  dryRun?: boolean;
  idempotencyKey?: string;
}

/** A client of the panel's API, as the add-on. */
export class Panel {
  socketPath: string;
  token: string;
  #paths = new Map<string, string>();

  constructor(socketPath: string, token: string) {
    this.socketPath = socketPath;
    this.token = token;
  }

  /** Calls the API and returns what it answered, decoded from JSON. */
  do(method: string, path: string, body?: unknown, headers: Record<string, string> = {}): Promise<any> {
    return new Promise((resolve, reject) => {
      const data = body === undefined ? undefined : Buffer.from(JSON.stringify(body));
      const req = request(
        {
          socketPath: this.socketPath, method, path,
          headers: {
            Authorization: "Bearer " + this.token, Accept: "application/json",
            ...(data ? { "Content-Type": "application/json", "Content-Length": data.length } : {}),
            ...headers,
          },
        },
        (res) => {
          const chunks: Buffer[] = [];
          res.on("data", (c: Buffer) => chunks.push(c));
          res.on("end", () => {
            const raw = Buffer.concat(chunks).toString("utf8");
            let out: any;
            try {
              out = raw ? JSON.parse(raw) : undefined;
            } catch {
              out = undefined;
            }
            if ((res.statusCode ?? 500) >= 400) reject(new APIError(res.statusCode ?? 500, out ?? {}));
            else resolve(out);
          });
        },
      );
      req.on("error", reject);
      req.end(data);
    });
  }

  async #kindPath(kind: string): Promise<string> {
    let path = this.#paths.get(kind);
    if (!path) {
      path = (await this.do("GET", "/api/v1/kinds/" + encodeURIComponent(kind)))["path"] as string;
      this.#paths.set(kind, path);
    }
    return path;
  }

  static #change(path: string, opts: ChangeOptions): [string, Record<string, string>] {
    const p = opts.dryRun ? path + (path.includes("?") ? "&" : "?") + "dryRun=true" : path;
    return [p, opts.idempotencyKey ? { "Idempotency-Key": opts.idempotencyKey } : {}];
  }

  /** Returns a page of a kind's resources, {items, next}. */
  async list(kind: string, query: Record<string, string> = {}): Promise<{ items: any[]; next?: string }> {
    const q = new URLSearchParams(Object.entries(query).filter(([, v]) => v));
    const path = await this.#kindPath(kind);
    return this.do("GET", q.size ? `${path}?${q}` : path);
  }

  /** Returns every resource of a kind, page after page. */
  async all(kind: string, query: Record<string, string> = {}): Promise<any[]> {
    const items: any[] = [];
    let cursor = "";
    do {
      const page = await this.list(kind, { ...query, ...(cursor ? { cursor } : {}) });
      items.push(...(page.items ?? []));
      cursor = page.next ?? "";
    } while (cursor);
    return items;
  }

  /** Returns one resource of a kind. */
  async get(kind: string, id: string): Promise<any> {
    return this.do("GET", `${await this.#kindPath(kind)}/${encodeURIComponent(id)}`);
  }

  /** Creates a resource and returns the change set. */
  async create(kind: string, resource: { spec: unknown; labels?: Record<string, string>; secrets?: Record<string, string>; id?: string }, opts: ChangeOptions = {}): Promise<any> {
    const [path, headers] = Panel.#change(await this.#kindPath(kind), opts);
    return this.do("POST", path, resource, headers);
  }

  /** Changes a resource and returns the change set. */
  async update(kind: string, id: string, update: { spec?: unknown; labels?: Record<string, string>; revision?: number; secrets?: Record<string, string> }, opts: ChangeOptions = {}): Promise<any> {
    const [path, headers] = Panel.#change(`${await this.#kindPath(kind)}/${encodeURIComponent(id)}`, opts);
    return this.do("PUT", path, update, headers);
  }

  /** Deletes a resource and returns the change set. */
  async delete(kind: string, id: string, opts: ChangeOptions = {}): Promise<any> {
    const [path, headers] = Panel.#change(`${await this.#kindPath(kind)}/${encodeURIComponent(id)}`, opts);
    return this.do("DELETE", path, undefined, headers);
  }

  /** Runs an action of a resource and returns the change set. */
  async action(kind: string, id: string, action: string, input: unknown = {}, opts: ChangeOptions = {}): Promise<any> {
    const base = `${await this.#kindPath(kind)}/${encodeURIComponent(id)}/actions/${encodeURIComponent(action)}`;
    const [path, headers] = Panel.#change(base, opts);
    return this.do("POST", path, input, headers);
  }

  /** Returns a secret of a resource the add-on may read, when it was allowed to read secrets. */
  async secret(ref: string): Promise<string> {
    return (await this.do("GET", "/secrets/" + ref.split("/").map(encodeURIComponent).join("/")))["value"];
  }
}

/** Returns a client from what systemd hands the add-on. */
export function connectPanel(): Panel {
  const socket = process.env[envPanelSocket];
  if (!socket) throw new NoPanelError(`the environment names no panel socket; systemd sets ${envPanelSocket} for add-ons it starts`);
  const token = readFileSync(join(process.env["CREDENTIALS_DIRECTORY"] ?? "", "token"), "utf8").trim();
  return new Panel(socket, token);
}
