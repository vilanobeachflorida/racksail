// Holds what the fake panel sends an add-on, and what the add-on answers,
// to spec/addon-protocol.json, as JSON Schema reads the keywords the
// document uses.
import { readFileSync } from "node:fs";
import { createServer, request as httpRequest, type Server } from "node:http";
import { isIP } from "node:net";
import type { Addon } from "../src/index.ts";

type Schema = boolean | { readonly [key: string]: unknown };
type Media = Record<string, { schema?: Schema }>;
export type Operation = { operationId?: string; requestBody?: { content?: Media }; responses?: Record<string, { content?: Media }> };

const isRecord = (v: unknown): v is Record<string, unknown> => typeof v === "object" && v !== null && !Array.isArray(v);

export class Protocol {
  readonly paths: Record<string, Record<string, Operation>>;
  readonly schemas: Record<string, Schema>;
  #patterns = new Map<string, RegExp>();

  constructor() {
    const doc = JSON.parse(readFileSync(new URL("../../../spec/addon-protocol.json", import.meta.url), "utf8"));
    this.paths = doc.paths;
    this.schemas = doc.components.schemas;
  }

  /** What the document says of a method and path: a path of its own before a template, in which {path} takes the rest. */
  operation(method: string, path: string): Operation | undefined {
    const m = method.toLowerCase();
    const own = this.paths[path]?.[m];
    if (own) return own;
    const got = path.split("/");
    for (const [template, ops] of Object.entries(this.paths)) {
      if (!template.includes("{")) continue;
      const want = template.split("/");
      const rest = want[want.length - 1] === "{path}";
      if (got.length < want.length || (!rest && got.length !== want.length)) continue;
      const fits = want.every((w, i) => (w.startsWith("{") ? got[i] !== "" : w === got[i]));
      if (fits && ops[m]) return ops[m];
    }
    return undefined;
  }

  /** Where v doesn't follow schema. */
  check(schema: Schema | undefined, v: unknown, at = "body"): string[] {
    const out: string[] = [];
    this.#walk(schema ?? true, v, at, out);
    return out;
  }

  #walk(schema: Schema, v: unknown, at: string, out: string[]): void {
    const bad = (what: string): void => {
      out.push(`${at}: ${what}`);
    };
    if (typeof schema === "boolean") {
      if (!schema) bad("nothing may be here");
      return;
    }
    const ref = schema["$ref"];
    if (typeof ref === "string") {
      const target = this.schemas[ref.replace("#/components/schemas/", "")];
      if (target === undefined) return bad(`the document has no ${ref}`);
      this.#walk(target, v, at, out);
    }
    if ("type" in schema && !typeIs(schema["type"], v)) return bad(`${short(v)} isn't of type ${JSON.stringify(schema["type"])}`);
    const enumerated = schema["enum"];
    if (Array.isArray(enumerated) && !enumerated.some((e) => JSON.stringify(e) === JSON.stringify(v))) bad(`${short(v)} isn't one of ${JSON.stringify(enumerated)}`);
    if (isRecord(v)) {
      const props = isRecord(schema["properties"]) ? schema["properties"] : {};
      for (const r of Array.isArray(schema["required"]) ? schema["required"] : []) if (!(String(r) in v)) bad(`${r} is missing`);
      for (const [k, val] of Object.entries(v)) {
        const p = props[k];
        if (p !== undefined) {
          this.#walk(p as Schema, val, `${at}.${k}`, out);
          continue;
        }
        const more = schema["additionalProperties"];
        if (more === false) bad(`${k} isn't a field the document has`);
        else if (isRecord(more)) this.#walk(more, val, `${at}.${k}`, out);
      }
    } else if (Array.isArray(v)) {
      const most = schema["maxItems"];
      if (typeof most === "number" && v.length > most) bad(`${v.length} items, more than ${most}`);
      const items = schema["items"];
      if (items !== undefined) v.forEach((it, i) => this.#walk(items as Schema, it, `${at}[${i}]`, out));
    } else if (typeof v === "string") {
      const n = [...v].length;
      const least = schema["minLength"], most = schema["maxLength"], pattern = schema["pattern"], format = schema["format"];
      if (typeof least === "number" && n < least) bad(`${JSON.stringify(v)} is shorter than ${least}`);
      if (typeof most === "number" && n > most) bad(`${JSON.stringify(v)} is longer than ${most}`);
      if (typeof pattern === "string" && !this.#pattern(pattern).test(v)) bad(`${JSON.stringify(v)} doesn't match ${pattern}`);
      if (typeof format === "string" && !formatted(format, v)) bad(`${JSON.stringify(v)} isn't a ${format}`);
    } else if (typeof v === "number") {
      const least = schema["minimum"], most = schema["maximum"], format = schema["format"];
      if (typeof least === "number" && v < least) bad(`${v} is below ${least}`);
      if (typeof most === "number" && v > most) bad(`${v} is above ${most}`);
      if (format === "int32" && (v < -(2 ** 31) || v >= 2 ** 31)) bad(`${v} isn't an int32`);
    }
  }

  #pattern(source: string): RegExp {
    let re = this.#patterns.get(source);
    if (!re) this.#patterns.set(source, (re = new RegExp(source, "u")));
    return re;
  }
}

function typeIs(t: unknown, v: unknown): boolean {
  if (Array.isArray(t)) return t.some((one) => typeIs(one, v));
  switch (t) {
    case "object": return isRecord(v);
    case "array": return Array.isArray(v);
    case "string": return typeof v === "string";
    case "integer": return typeof v === "number" && Number.isInteger(v);
    case "number": return typeof v === "number";
    case "boolean": return typeof v === "boolean";
    case "null": return v === null;
  }
  return false;
}

function formatted(format: string, s: string): boolean {
  switch (format) {
    case "date-time": return /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$/i.test(s) && !Number.isNaN(Date.parse(s));
    case "uri": return URL.canParse(s);
    case "ip": return isIP(s) !== 0;
  }
  return true;
}

function short(v: unknown): string {
  const s = JSON.stringify(v) ?? String(v);
  return s.length > 80 ? s.slice(0, 80) + "…" : s;
}

/** The calls and answers a checked add-on's fake panel exchanged, and what in them the document doesn't allow. */
export interface Checked {
  problems: string[];
  bodies: number;
}

/**
 * Puts a proxy between the fake panel and the add-on, which serves next to
 * the socket the panel calls, so every call and answer is held to the
 * document: the bodies of hooks, capabilities, kinds and health, as routes
 * and screens answer whatever they serve.
 */
export function checkCalls(addon: Addon, protocol: Protocol): Checked {
  const seen: Checked = { problems: [], bodies: 0 };
  const listen = addon.listen.bind(addon);
  const report = (what: string, schema: Schema | undefined, raw: Buffer) => {
    seen.bodies++;
    let v: unknown;
    try {
      v = JSON.parse(raw.toString("utf8"));
    } catch {
      seen.problems.push(`${what} ${JSON.stringify(raw.subarray(0, 80).toString())}, which isn't JSON`);
      return;
    }
    for (const p of protocol.check(schema, v)) seen.problems.push(`${what} what the protocol doesn't allow: ${p}`);
  };
  addon.listen = async (path = "") => {
    const innerPath = path + ".inner";
    const inner = await listen(innerPath);
    const proxy: Server = createServer((req, res) => {
      const chunks: Buffer[] = [];
      req.on("data", (c: Buffer) => chunks.push(c));
      req.on("end", () => {
        const sent = Buffer.concat(chunks);
        const path = decodeURIComponent(new URL(req.url ?? "/", "http://addon").pathname);
        const where = `${req.method} ${path}`;
        const op = protocol.operation(req.method ?? "", path);
        const json = path === "/health" || /^\/(hooks|provide|kinds)\//.test(path);
        if (!op) seen.problems.push(`${where} isn't in the protocol document`);
        const requestSchema = op?.requestBody?.content?.["application/json"]?.schema;
        if (op && json && requestSchema !== undefined) report(`${where} sent`, requestSchema, sent);
        const forward = httpRequest({ socketPath: innerPath, method: req.method, path: req.url, headers: req.headers }, (answer) => {
          const back: Buffer[] = [];
          answer.on("data", (c: Buffer) => back.push(c));
          answer.on("end", () => {
            const raw = Buffer.concat(back);
            const status = answer.statusCode ?? 500;
            const declared = op?.responses?.[String(status)] ?? op?.responses?.["default"];
            if (op && !declared) seen.problems.push(`${where} answered ${status}, which the document doesn't have`);
            if (op && json && declared?.content) {
              const type = (answer.headers["content-type"] ?? "").split(";")[0]?.trim() ?? "";
              const media = declared.content[type];
              if (!media) seen.problems.push(`${where} answered ${status} with ${type}, which the document doesn't have`);
              else report(`${where} answered ${status}`, media.schema, raw);
            }
            const headers = { ...answer.headers };
            delete headers["transfer-encoding"];
            headers["content-length"] = String(raw.length);
            res.writeHead(status, headers);
            res.end(raw);
          });
        });
        forward.on("error", (e) => {
          res.writeHead(502);
          res.end(String(e));
        });
        forward.end(sent);
      });
    });
    await new Promise<void>((resolve) => proxy.listen(path, resolve));
    proxy.on("close", () => {
      inner.close();
      inner.closeAllConnections();
    });
    return proxy;
  };
  return seen;
}
