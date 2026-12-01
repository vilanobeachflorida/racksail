import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { type ApiClient, createApiClient } from "@/lib/api/client";

/** The part of JSON Schema the panel's API document uses. */
interface Schema {
  $ref?: string;
  type?: string | string[];
  properties?: Record<string, Schema>;
  required?: string[];
  items?: Schema;
  enum?: unknown[];
  const?: unknown;
  allOf?: Schema[];
  oneOf?: Schema[];
  anyOf?: Schema[];
  format?: string;
  minimum?: number;
}

interface Operation {
  responses?: Record<string, { content?: Record<string, { schema?: Schema }> }>;
  requestBody?: { content?: Record<string, { schema?: Schema }> };
  "x-racksail-kind"?: string;
  "x-racksail-operation"?: string;
  "x-racksail-risk"?: string;
}

interface Document {
  paths: Record<string, Record<string, Operation>>;
  components: { schemas: Record<string, Schema> };
}

const spec = join(
  dirname(fileURLToPath(import.meta.url)),
  "..",
  "..",
  "..",
  "spec",
  "openapi.json",
);

let document: Document | undefined;

/** The panel's API document, read once per test file. */
function apiDocument(): Document {
  document ??= JSON.parse(readFileSync(spec, "utf8")) as Document;
  return document;
}

/** A moment every date in the answers is, so formatting them never fails. */
export const emptyPanelTime = "2026-10-15T12:00:00Z";

/**
 * What every other string in the answers is: a Greek letter, which the
 * pseudo-locale checks tell apart from words that skipped the catalogs, as
 * the tests' other data is Greek.
 */
export const emptyPanelText = "δ";

/** Strings of a format, which code may parse. */
const formatted: Record<string, string> = {
  "date-time": emptyPanelTime,
  date: emptyPanelTime.slice(0, 10),
  uri: "https://192.0.2.1/",
  ip: "192.0.2.1",
  email: `${emptyPanelText}@${emptyPanelText}.${emptyPanelText}`,
};

/**
 * The least an answer of the schema can be: required properties only, empty
 * lists, zeros, false, a Greek letter for text and the first value of an
 * enum. A panel that answers with it holds nothing, so its screens show
 * what they show before anything exists.
 */
function least(schema: Schema | undefined, doc: Document, seen: ReadonlySet<string>): unknown {
  if (!schema) {
    return undefined;
  }
  if (schema.$ref) {
    const name = schema.$ref.slice(schema.$ref.lastIndexOf("/") + 1);
    // A schema that holds itself, such as a tree, stops at the first level.
    if (seen.has(name)) {
      return undefined;
    }
    return least(doc.components.schemas[name], doc, new Set([...seen, name]));
  }
  if (schema.const !== undefined) {
    return schema.const;
  }
  if (schema.enum && schema.enum.length > 0) {
    return schema.enum[0];
  }
  if (schema.allOf) {
    const parts = schema.allOf.map((part) => least(part, doc, seen));
    return parts.every((part) => typeof part === "object" && part !== null && !Array.isArray(part))
      ? Object.assign({}, ...parts)
      : parts[0];
  }
  const choices = schema.oneOf ?? schema.anyOf;
  if (choices) {
    return least(
      choices.find((choice) => choice.type !== "null"),
      doc,
      seen,
    );
  }
  const type = Array.isArray(schema.type) ? schema.type.find((t) => t !== "null") : schema.type;
  switch (type) {
    case "string":
      return (schema.format ? formatted[schema.format] : undefined) ?? emptyPanelText;
    case "integer":
    case "number":
      return schema.minimum ?? 0;
    case "boolean":
      return false;
    case "array":
      return [];
    case "object":
    case undefined: {
      if (!schema.properties) {
        return type === "object" ? {} : undefined;
      }
      const out: Record<string, unknown> = {};
      for (const name of schema.required ?? []) {
        const value = least(schema.properties[name], doc, seen);
        if (value !== undefined) {
          out[name] = value;
        }
      }
      return out;
    }
    default:
      return undefined;
  }
}

/** The schema a reference names, or the schema itself. */
function resolved(schema: Schema | undefined, doc: Document): Schema | undefined {
  return schema?.$ref
    ? doc.components.schemas[schema.$ref.slice(schema.$ref.lastIndexOf("/") + 1)]
    : schema;
}

// Keywords whose objects name schemas, where a property may well be called
// description, and keywords whose values are data rather than schemas.
const naming = new Set(["properties", "patternProperties", "$defs", "definitions"]);
const data = new Set(["default", "const", "enum", "example"]);

// Fields' help and examples are the API's English, which the panel's forms
// show as the server sends them, since they're made of the API's
// descriptions; the pseudo-locale sweep looks for the panel's own words.
const serverWords = new Set(["description", "examples"]);

/**
 * The schema with what it references written in, as the panel describes a
 * kind's settings and status to forms, without the server's own words. A
 * schema that holds itself stops at the first level.
 */
function inlined(schema: unknown, doc: Document, seen: ReadonlySet<string>): unknown {
  if (Array.isArray(schema)) {
    return schema.map((s) => inlined(s, doc, seen));
  }
  if (schema === null || typeof schema !== "object") {
    return schema;
  }
  const ref = (schema as Schema).$ref;
  if (ref) {
    const name = ref.slice(ref.lastIndexOf("/") + 1);
    return seen.has(name)
      ? {}
      : inlined(doc.components.schemas[name], doc, new Set([...seen, name]));
  }
  return Object.fromEntries(
    Object.entries(schema)
      .filter(([key]) => !serverWords.has(key))
      .map(([key, value]) => [
        key,
        data.has(key)
          ? value
          : naming.has(key) && value !== null && typeof value === "object"
            ? Object.fromEntries(
                Object.entries(value).map(([name, s]) => [name, inlined(s, doc, seen)]),
              )
            : inlined(value, doc, seen),
      ]),
  );
}

/** A kind as GET /api/v1/kinds describes it, with what an empty panel knows of it. */
interface KindDescription {
  name: string;
  module: string;
  title: string;
  plural: string;
  description: string;
  prefix: string;
  scope: "server" | "account";
  path: string;
  risks: { create: string; update: string; delete: string };
  actions: { name: string; title: string; summary: string; risk: string }[];
  indexes: never[];
  events: never[];
  ui: Record<string, never>;
  backup: { covered: boolean };
  spec: unknown;
  status: unknown;
}

let kinds: KindDescription[] | undefined;

/**
 * Every kind whose operations the API document names, as the panel lists
 * them: screens find their kinds' paths, scopes and actions in that list,
 * which a real panel always has for the modules that are on.
 */
function kindsFromDocument(): KindDescription[] {
  if (kinds) {
    return kinds;
  }
  const doc = apiDocument();
  const found = new Map<string, KindDescription>();
  const operations = Object.entries(doc.paths).flatMap(([path, ops]) =>
    Object.entries(ops).map(([method, op]) => ({ path, method, op })),
  );
  for (const { path, method, op } of operations) {
    const name = op["x-racksail-kind"];
    if (method !== "get" || !name || op["x-racksail-operation"] !== "list") {
      continue;
    }
    // A kind's own operations are under its module, as the panel describes
    // it; another list of it, such as the modules' own, comes second.
    if (found.has(name) && !path.startsWith(`/api/v1/${name.slice(0, name.indexOf("."))}/`)) {
      continue;
    }
    const create = doc.paths[path]?.post;
    const request = resolved(create?.requestBody?.content?.["application/json"]?.schema, doc);
    const page = resolved(op.responses?.["200"]?.content?.["application/json"]?.schema, doc);
    const item = resolved(page?.properties?.items?.items, doc);
    const idHelp = (request?.properties?.id as { description?: string } | undefined)?.description;
    const scopeHelp =
      (request?.properties?.scope as { description?: string } | undefined)?.description ?? "";
    const risk = (method: string, at: string) =>
      doc.paths[at]?.[method]?.["x-racksail-risk"] ?? "low";
    found.set(name, {
      name,
      module: name.slice(0, name.indexOf(".")),
      title: emptyPanelText,
      plural: path.slice(path.lastIndexOf("/") + 1),
      description: emptyPanelText,
      prefix: /starting with (\w+)_/.exec(idHelp ?? "")?.[1] ?? "item",
      scope: /^The account/.test(scopeHelp) ? "account" : "server",
      path,
      risks: {
        create: risk("post", path),
        update: risk("put", `${path}/{id}`),
        delete: risk("delete", `${path}/{id}`),
      },
      actions: operations
        .filter(
          (o) =>
            o.method === "post" &&
            o.op["x-racksail-kind"] === name &&
            o.path.startsWith(`${path}/{id}/actions/`),
        )
        .map((o) => ({
          name: o.path.slice(o.path.lastIndexOf("/") + 1),
          title: emptyPanelText,
          summary: emptyPanelText,
          risk: o.op["x-racksail-risk"] ?? "low",
        })),
      indexes: [],
      events: [],
      ui: {},
      backup: { covered: true },
      spec: inlined(request?.properties?.spec, doc, new Set()) ?? { type: "object" },
      status: inlined(item?.properties?.status, doc, new Set()) ?? { type: "object" },
    });
  }
  kinds = [...found.values()].sort((a, b) => a.name.localeCompare(b.name));
  return kinds;
}

/**
 * A module's kinds as an empty panel lists them: their names and plurals,
 * whether they can be made, and the schemas of their settings and status.
 */
export function emptyPanelKinds(
  module: string,
): { name: string; plural: string; creatable: boolean; spec: unknown; status: unknown }[] {
  const doc = apiDocument();
  return kindsFromDocument()
    .filter((k) => k.module === module)
    .map((k) => ({
      name: k.name,
      plural: k.plural,
      creatable: Boolean(doc.paths[k.path]?.post),
      spec: k.spec,
      status: k.status,
    }));
}

interface Route {
  method: string;
  pattern: RegExp;
  params: number;
  answer: () => Response;
}

let compiled: Route[] | undefined;

/** Every operation of the API document, with the least answer it documents. */
function routes(): Route[] {
  if (compiled) {
    return compiled;
  }
  const doc = apiDocument();
  const out: Route[] = [];
  for (const [path, operations] of Object.entries(doc.paths)) {
    const pattern = new RegExp(
      `^${path.replace(/[.*+?^$()|[\]\\]/g, "\\$&").replace(/\\?\{[^}]+\\?\}/g, "[^/]+")}$`,
    );
    const params = (path.match(/\{/g) ?? []).length;
    for (const [method, operation] of Object.entries(operations)) {
      const success = Object.entries(operation.responses ?? {})
        .filter(([status]) => /^2\d\d$/.test(status))
        .sort(([a], [b]) => a.localeCompare(b))[0];
      const content = success?.[1].content ?? {};
      const status = Number(success?.[0] ?? 204);
      const json = content["application/json"];
      const answer = (): Response => {
        if (json) {
          return new Response(JSON.stringify(least(json.schema, doc, new Set()) ?? null), {
            status,
            headers: { "Content-Type": "application/json" },
          });
        }
        if (status === 204 || Object.keys(content).length === 0) {
          return new Response(null, { status: status === 200 ? 204 : status });
        }
        return new Response("", {
          status,
          headers: { "Content-Type": Object.keys(content)[0] ?? "" },
        });
      };
      out.push({ method: method.toUpperCase(), pattern, params, answer });
    }
  }
  // A path without parameters wins over one with them, as /zones/reverse
  // over /zones/{id}.
  compiled = out.sort((a, b) => a.params - b.params);
  return compiled;
}

/** Answers of an empty panel, by method and path, given ahead of the document's. */
export type Answers = Record<string, (request: Request) => Response | Promise<Response>>;

/**
 * An API client for a panel that holds nothing: each operation answers with
 * the least its schema allows, so every screen renders as it does before
 * anything exists. The session answers 404, as a panel without sessions
 * does, so every module is on and nothing is hidden for lack of a
 * permission. answers replace what the document gives, and requests that
 * failing picks answer 500, as a panel with a fault does.
 */
export function emptyPanel(
  answers: Answers = {},
  failing: (request: Request, path: string) => boolean = () => false,
): ApiClient {
  return createApiClient({
    baseUrl: "http://panel.test",
    fetch: async (request: Request) => {
      const path = new URL(request.url).pathname;
      if (failing(request, path)) {
        return new Response("internal error", { status: 500 });
      }
      const given = answers[`${request.method} ${path}`];
      if (given) {
        return given(request);
      }
      if (path === "/api/v1/session") {
        return new Response("not found", { status: 404 });
      }
      if (request.method === "GET" && path === "/api/v1/kinds") {
        return new Response(JSON.stringify({ kinds: kindsFromDocument() }), {
          headers: { "Content-Type": "application/json" },
        });
      }
      const kind = /^\/api\/v1\/kinds\/([^/]+)$/.exec(path);
      if (request.method === "GET" && kind) {
        const found = kindsFromDocument().find((k) => k.name === decodeURIComponent(kind[1] ?? ""));
        return found
          ? new Response(JSON.stringify(found), { headers: { "Content-Type": "application/json" } })
          : new Response("not found", { status: 404 });
      }
      const route = routes().find((r) => r.method === request.method && r.pattern.test(path));
      if (route && request.method === "GET" && /^\/api\/v1\/modules\/[^/]+$/.test(path)) {
        return moduleInfo(route.answer());
      }
      return route ? route.answer() : new Response("not found", { status: 404 });
    },
  });
}

/**
 * A module as the panel describes it, which on a new server is on with
 * its settings as their schema leaves them: the module's resource, which
 * holds them, and the schema itself, both of which the document leaves
 * optional, as a module that isn't installed has neither.
 */
async function moduleInfo(least: Response): Promise<Response> {
  const info = (await least.json()) as { resource?: string; manifest?: { settings?: unknown } };
  return new Response(
    JSON.stringify({
      ...info,
      resource: info.resource ?? "mod_01k70000000000000000000001",
      manifest: { ...info.manifest, settings: info.manifest?.settings ?? { type: "object" } },
    }),
    { headers: { "Content-Type": "application/json" } },
  );
}
