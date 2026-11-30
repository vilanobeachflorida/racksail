import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { createIntl } from "react-intl";
import type { Kind } from "@/app/screens/resources/kinds";
import { type ApiClient, createApiClient } from "@/lib/api/client";
import { createFormatters } from "@/lib/format";
import { json } from "./render";

/**
 * A fake panel made from the API document, spec/openapi.json, which the
 * panel's tests keep in step with what it serves: every operation answers
 * with a value of the schema of its answer, made up from the schema alone,
 * its words in Greek, so a screen shown against it in the en-XA
 * pseudo-locale shows its own words accented and the data in another
 * script. Every kind has one resource, as a module's settings always do,
 * other lists are empty and optional fields are left out, and the session
 * isn't served, so the UI runs as it does without one, with every module
 * on and everything allowed. The kinds are those the document has
 * operations for, with the schemas it gives their settings and status, and
 * a module's settings, which its manifest has rather than the document,
 * are a field of Greek words.
 */

// A JSON Schema as the API document writes them.
interface Schema {
  $ref?: string;
  type?: string | string[];
  enum?: unknown[];
  const?: unknown;
  format?: string;
  minimum?: number;
  title?: string;
  description?: string;
  examples?: unknown[];
  properties?: Record<string, Schema>;
  additionalProperties?: Schema | boolean;
  required?: string[];
  items?: Schema;
  allOf?: Schema[];
  oneOf?: Schema[];
  anyOf?: Schema[];
}

interface OperationObject {
  "x-racksail-kind"?: string;
  "x-racksail-operation"?: string;
  "x-racksail-risk"?: string;
  "x-racksail-long"?: boolean;
  "x-racksail-destructive"?: boolean;
  "x-racksail-reversible"?: boolean;
  requestBody?: { content?: Record<string, { schema?: Schema }> };
  responses?: Record<string, { content?: Record<string, { schema?: Schema }> }>;
}

interface Document {
  paths: Record<string, Record<string, OperationObject>>;
  components: { schemas: Record<string, Schema> };
}

interface Operation {
  method: string;
  segments: string[];
  answer: Schema | null;
  /** Whether it lists a kind's resources. */
  list: boolean;
}

const repo = join(dirname(fileURLToPath(import.meta.url)), "..", "..", "..");
const document: Document = JSON.parse(readFileSync(join(repo, "spec", "openapi.json"), "utf8"));

function jsonSchema(content: Record<string, { schema?: Schema }> | undefined): Schema | null {
  return content?.["application/json"]?.schema ?? null;
}

function success(op: OperationObject): Schema | null {
  const [, answer] =
    Object.entries(op.responses ?? {})
      .filter(([status]) => /^2\d\d$/.test(status))
      .sort(([a], [b]) => a.localeCompare(b))[0] ?? [];
  return jsonSchema(answer?.content);
}

/** Every operation of the API document with the JSON schema of its answer, if it answers with JSON. */
const operations: Operation[] = Object.entries(document.paths).flatMap(([path, item]) =>
  Object.entries(item).map(([method, op]) => ({
    method: method.toUpperCase(),
    segments: path.split("/"),
    answer: success(op),
    list: op["x-racksail-operation"] === "list" && op["x-racksail-kind"] !== undefined,
  })),
);

/**
 * The operation a request is for. Where two paths match, as
 * /web/sites/{id} and /web/sites/new would, the one with more fixed
 * segments wins, as it does in the panel's router.
 */
function operationFor(method: string, pathname: string): Operation | undefined {
  const segments = pathname.split("/");
  let best: Operation | undefined;
  let bestFixed = -1;
  for (const op of operations) {
    if (op.method !== method || op.segments.length !== segments.length) {
      continue;
    }
    let fixed = 0;
    const matches = op.segments.every((s, i) => {
      if (s.startsWith("{") && s.endsWith("}")) {
        return true;
      }
      fixed++;
      return s === decodeURIComponent(segments[i] ?? "");
    });
    if (matches && fixed > bestFixed) {
      best = op;
      bestFixed = fixed;
    }
  }
  return best;
}

function resolve(schema: Schema): Schema {
  let current = schema;
  for (let i = 0; current.$ref && i < 20; i++) {
    const name = current.$ref.slice(current.$ref.lastIndexOf("/") + 1);
    current = { ...(document.components.schemas[name] ?? {}), ...withoutRef(current) };
  }
  return current;
}

function withoutRef(schema: Schema): Schema {
  const { $ref: _ref, ...rest } = schema;
  return rest;
}

/** A word of data: test data is in Greek, so text in Latin letters on a screen didn't come from it. */
export const dataWord = "δοκιμή";

/** The moments in answers: every date and time is one of these. */
const moments = ["2026-10-15T12:00:00Z", "2026-10-15"];

/** The address in answers, whose scheme is the one part of the data in Latin letters. */
const site = "https://παράδειγμα.ελ/";

/** The values in answers that screens show as they are and aren't all Greek. */
export const latinData: readonly string[] = [site];

/** A value of a schema, made from the schema alone. */
export function sample(given: Schema, depth = 0): unknown {
  const schema = resolve(given);
  if (schema.const !== undefined) {
    return schema.const;
  }
  if (schema.enum?.length) {
    return schema.enum.find((v) => v !== null) ?? null;
  }
  if (schema.allOf?.length) {
    return Object.assign({}, ...schema.allOf.map((s) => sample(s, depth)));
  }
  const variant = schema.oneOf?.[0] ?? schema.anyOf?.[0];
  if (variant) {
    return sample(variant, depth);
  }
  const type = Array.isArray(schema.type) ? schema.type.find((t) => t !== "null") : schema.type;
  switch (type) {
    case "object": {
      if (depth > 6) {
        return {};
      }
      // Only what the API always sends: an optional field left out is one
      // that isn't set, such as a network change nobody has to keep.
      const required = new Set(schema.required ?? []);
      return Object.fromEntries(
        Object.entries(schema.properties ?? {})
          .filter(([key]) => required.has(key))
          .map(([key, value]) => [key, sample(value, depth + 1)]),
      );
    }
    case "array":
      return [];
    case "string":
      switch (schema.format) {
        case "date-time":
          return moments[0];
        case "date":
          return moments[1];
        case "uri":
        case "url":
          return site;
        case "email":
          return "άννα@παράδειγμα.ελ";
        case "ipv4":
          return "192.0.2.10";
        case "ipv6":
          return "2001:db8::10";
        case "byte":
          return "";
        default:
          return dataWord;
      }
    case "integer":
    case "number":
      return Math.max(1, schema.minimum ?? 1);
    case "boolean":
      return false;
    case "null":
      return null;
    default:
      // Values of any type, such as a resource's spec, hold nothing yet.
      return {};
  }
}

/**
 * A schema as a kind's description carries it: with every reference put in
 * place, as forms read it, and its words, which are the panel's English
 * that screens show when no catalog has a field's, in Greek.
 */
function served(given: Schema, depth = 0): Schema {
  const schema = resolve(given);
  if (depth > 8) {
    return {};
  }
  const { examples: _examples, ...out } = schema;
  if (out.title !== undefined) {
    out.title = dataWord;
  }
  if (out.description !== undefined) {
    out.description = dataWord;
  }
  if (out.properties) {
    out.properties = Object.fromEntries(
      Object.entries(out.properties).map(([key, value]) => [key, served(value, depth + 1)]),
    );
  }
  if (out.items) {
    out.items = served(out.items, depth + 1);
  }
  if (out.additionalProperties && typeof out.additionalProperties === "object") {
    out.additionalProperties = served(out.additionalProperties, depth + 1);
  }
  for (const key of ["allOf", "oneOf", "anyOf"] as const) {
    if (out[key]) {
      out[key] = out[key].map((s) => served(s, depth + 1));
    }
  }
  return out;
}

/** The kinds the API document has operations for: a list of each, and its actions. */
function documentKinds(): Kind[] {
  const kinds: Kind[] = [];
  for (const [path, item] of Object.entries(document.paths)) {
    const name = item.get?.["x-racksail-kind"];
    if (!name || item.get?.["x-racksail-operation"] !== "list") {
      continue;
    }
    // A kind listed at two paths, as the modules are, is the one at its
    // module's.
    const module = name.slice(0, name.indexOf("."));
    const listed = kinds.findIndex((k) => k.name === name);
    if (listed >= 0 && !path.startsWith(`/api/v1/${module}/`)) {
      continue;
    }
    const resource = document.paths[`${path}/{id}`]?.get;
    const shape = resource && success(resource) ? resolve(success(resource) as Schema) : {};
    const actions = Object.entries(document.paths)
      .filter(([p, it]) => p.startsWith(`${path}/{id}/actions/`) && it.post)
      .map(([p, it]) => {
        const op = it.post as OperationObject;
        const input = jsonSchema(op.requestBody?.content);
        return {
          name: p.slice(p.lastIndexOf("/") + 1),
          op,
          input: input ? served(input) : null,
        };
      });
    const kind: Kind = {
      name,
      module,
      title: dataWord,
      plural: path.slice(path.lastIndexOf("/") + 1),
      description: dataWord,
      prefix: `ψ${listed >= 0 ? listed : kinds.length}`,
      scope: "server",
      path,
      risks: { create: "low", update: "low", delete: "high" },
      actions: actions.map((a) => ({
        name: a.name,
        title: dataWord,
        summary: dataWord,
        description: dataWord,
        risk: (a.op["x-racksail-risk"] ?? "low") as NonNullable<Kind["actions"]>[number]["risk"],
        event: `${name}.${a.name}`,
        hasInput: a.input !== null,
        long: a.op["x-racksail-long"] === true,
        destructive: a.op["x-racksail-destructive"] === true,
        reversible: a.op["x-racksail-reversible"] === true,
      })),
      inputs: Object.fromEntries(actions.flatMap((a) => (a.input ? [[a.name, a.input]] : []))),
      indexes: [],
      events: [],
      ui: {},
      backup: { covered: true },
      spec: shape.properties?.spec ? served(shape.properties.spec) : { type: "object" },
      status: shape.properties?.status ? served(shape.properties.status) : { type: "object" },
    };
    if (listed >= 0) {
      kinds[listed] = kind;
    } else {
      kinds.push(kind);
    }
  }
  return kinds;
}

/** The kinds every fake panel of this file describes. */
export const kinds: readonly Kind[] = documentKinds();

/** The numbers screens show: 1, or a field's least when it's more, and 0 counting what's empty. */
const numbers = new Set<number>([0, 1]);
(function minimums(value: unknown): void {
  if (Array.isArray(value)) {
    value.forEach(minimums);
  } else if (value && typeof value === "object") {
    const { minimum } = value as Schema;
    if (typeof minimum === "number") {
      numbers.add(minimum);
    }
    Object.values(value).forEach(minimums);
  }
})(document.components.schemas);

/**
 * What the browser's Intl writes in a locale for the moments and numbers
 * in answers, as screens format them: dates, times and how long ago, and
 * numbers in every unit. They're the locale's words for the data, which
 * no catalog has.
 */
export function formattedValues(locale: string): string[] {
  const intl = createIntl({ locale, messages: {}, onError: () => {} });
  const f = createFormatters(intl);
  const out = new Set<string>();
  const styles = ["full", "long", "medium", "short", undefined] as const;
  for (const moment of moments) {
    const date = new Date(moment);
    out.add(f.date(date)).add(f.time(date)).add(f.dateTime(date)).add(f.relative(date));
    for (const dateStyle of styles) {
      for (const timeStyle of styles) {
        out.add(intl.formatDate(date, { dateStyle, timeStyle }));
      }
    }
  }
  const units = Intl.supportedValuesOf("unit");
  for (const value of numbers) {
    out
      .add(f.bytes(value))
      .add(f.bytes(value, { perSecond: true }))
      .add(f.duration(value));
    for (const unit of [...units, ...units.map((u) => `${u}-per-second`)]) {
      for (const unitDisplay of ["long", "short", "narrow"] as const) {
        out.add(intl.formatNumber(value, { style: "unit", unit, unitDisplay }));
      }
    }
  }
  return [...out];
}

/** A module as the panel describes it, with its resource and settings. */
function moduleInfo(id: string): unknown {
  const info = sample({ $ref: "#/components/schemas/ModuleInfo" }) as Record<string, unknown>;
  return {
    ...info,
    resource: "ψκ_01",
    manifest: {
      ...(info.manifest as Record<string, unknown>),
      id,
      settings: {
        type: "object",
        properties: { [dataWord]: { type: "string", title: dataWord } },
      },
    },
  };
}

type Route = (request: Request) => Response | Promise<Response>;

/**
 * An API client that answers every operation of the API document with a
 * value made from its schema, and the kinds with those of the document, or
 * from the given routes, by method and path, such as "GET /api/v1/version",
 * which take precedence.
 */
export function specApi(routes: Record<string, Route> = {}): ApiClient {
  const byName = new Map(kinds.map((k) => [k.name, k]));
  return createApiClient({
    baseUrl: "http://panel.test",
    fetch: async (request: Request) => {
      const { pathname } = new URL(request.url);
      const route = routes[`${request.method} ${pathname}`];
      if (route) {
        return route(request);
      }
      if (request.method === "GET" && pathname === "/api/v1/kinds") {
        return json({ kinds });
      }
      const kind = /^\/api\/v1\/kinds\/([^/]+)$/.exec(pathname);
      if (request.method === "GET" && kind) {
        const found = byName.get(decodeURIComponent(kind[1] ?? ""));
        return found ? json(found) : new Response("not found", { status: 404 });
      }
      const module = /^\/api\/v1\/modules\/([^/]+)$/.exec(pathname);
      if (request.method === "GET" && module) {
        return json(moduleInfo(decodeURIComponent(module[1] ?? "")));
      }
      const op =
        pathname === "/api/v1/session" ? undefined : operationFor(request.method, pathname);
      if (!op) {
        return new Response("not found", { status: 404 });
      }
      if (!op.answer) {
        return new Response(null, { status: 204 });
      }
      const answer = sample(op.answer) as Record<string, unknown>;
      const item = resolve(op.answer).properties?.items?.items;
      return json(op.list && item ? { ...answer, items: [sample(item)] } : answer);
    },
  });
}
