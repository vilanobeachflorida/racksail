import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { createIntl } from "react-intl";
import { parse as parseYAML } from "yaml";
import type { Kind } from "@/app/screens/resources/kinds";
import { type ApiClient, createApiClient } from "@/lib/api/client";
import { createFormatters } from "@/lib/format";
import { trackedFiles } from "../../scripts/tracked.mjs";
import { json } from "./render";

/**
 * A fake panel made from what the panel's tests keep in step with what it
 * serves: the API document, spec/openapi.json, the kinds as the panel
 * describes them, spec/kinds.json, and the modules' manifests. Every
 * operation answers with a value of the schema of its answer, made up from
 * the schema alone, its words in Greek, so a screen shown against it in a
 * pseudo-locale shows its own words marked and the data in another script.
 * Every list and map holds one item, as every kind has one resource, or,
 * for a panel with nothing in it yet, none; optional fields are left out,
 * and the session isn't served, so the UI runs as it does without one,
 * with every module on and everything allowed. The kinds are the
 * binary's, with their schemas and UI hints, and a module's settings are
 * those its manifest declares, both with the panel's English, which
 * screens show only where no catalog has their words. A kind's resources
 * are of the kind and belong where its resources do, as the API document
 * alone can't say: an account's or a reseller's, with its ID, or the
 * server's.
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

/** What a sample holds: lists and maps of one item or, empty, of none, and with full, every optional field. */
export interface SampleOptions {
  empty?: boolean;
  full?: boolean;
  /** How many more optional fields a full sample may fill, so schemas that nest deep stay small. */
  budget?: { left: number };
}

/** The most optional fields one full answer fills. */
const optionalFields = 2000;

/** A value of a schema, made from the schema alone. */
export function sample(given: Schema, depth = 0, givenOptions: SampleOptions = {}): unknown {
  const options =
    givenOptions.full && !givenOptions.budget
      ? { ...givenOptions, budget: { left: optionalFields } }
      : givenOptions;
  const { empty = false, full = false, budget } = options;
  const schema = resolve(given);
  if (schema.const !== undefined) {
    return schema.const;
  }
  if (schema.enum?.length) {
    return schema.enum.find((v) => v !== null) ?? null;
  }
  if (schema.allOf?.length) {
    return Object.assign({}, ...schema.allOf.map((s) => sample(s, depth, options)));
  }
  const variant = schema.oneOf?.[0] ?? schema.anyOf?.[0];
  if (variant) {
    return sample(variant, depth, options);
  }
  const type = Array.isArray(schema.type) ? schema.type.find((t) => t !== "null") : schema.type;
  switch (type) {
    case "object": {
      if (depth > 6) {
        return {};
      }
      // Only what the API always sends, unless full: an optional field
      // left out is one that isn't set, such as a network change nobody
      // has to keep, and set, it shows the parts of a screen it adds. A
      // full sample fills them as deep as screens show settings, within
      // its budget.
      const required = new Set(schema.required ?? []);
      const optional = full && depth <= 4 && budget !== undefined && budget.left > 0;
      const kept = Object.entries(schema.properties ?? {}).filter(
        ([key]) => optional || required.has(key),
      );
      if (optional) {
        budget.left -= kept.length;
      }
      const fields = kept.map(([key, value]) => [key, sample(value, depth + 1, options)]);
      const more = schema.additionalProperties;
      if (fields.length === 0 && more && typeof more === "object" && !empty) {
        fields.push([dataWord, sample(more, depth + 1, options)]);
      }
      return Object.fromEntries(fields);
    }
    case "array":
      return empty || !schema.items || depth > 6 ? [] : [sample(schema.items, depth + 1, options)];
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
 * The kinds as the panel describes them, with their schemas, from
 * spec/kinds.json. Their prefixes are in Greek, so the IDs forms choose
 * for new resources are data in another script too.
 */
function describedKinds(): Kind[] {
  const described = JSON.parse(readFileSync(join(repo, "spec", "kinds.json"), "utf8")) as {
    kinds: Kind[];
  };
  return described.kinds.map((kind, i) => ({ ...kind, prefix: `ψ${i}` }));
}

/** The kinds every fake panel of this file describes. */
export const kinds: readonly Kind[] = describedKinds();

/** The modules' manifests, by id: those git tracks, as the binary embeds them. */
export const manifests: Readonly<Record<string, Record<string, unknown>>> = Object.fromEntries(
  trackedFiles(join(repo, "modules"))
    .filter((file) => /^[^/]+\/manifest\.yaml$/.test(file))
    .map((file) => [
      file.slice(0, file.indexOf("/")),
      parseYAML(readFileSync(join(repo, "modules", file), "utf8")) as Record<string, unknown>,
    ]),
);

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
 * no catalog has. The names of units alone are unitNames, which pass only
 * where a form offers them to choose from.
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

/**
 * The names Intl gives units in a locale without a number, as a form's
 * unit picker offers them: "hr" or "day". They're the locale's words, but
 * only as a choice in a select; anywhere else, "day" was written into the
 * code.
 */
export function unitNames(locale: string): string[] {
  const intl = createIntl({ locale, messages: {}, onError: () => {} });
  const out = new Set<string>();
  for (const unit of Intl.supportedValuesOf("unit")) {
    for (const unitDisplay of ["long", "short", "narrow"] as const) {
      for (const part of intl.formatNumberToParts(1, { style: "unit", unit, unitDisplay })) {
        if (part.type === "unit") {
          out.add(part.value.trim());
        }
      }
    }
  }
  return [...out];
}

/**
 * The ID the sweeps' addresses give a resource, which is also the account
 * or reseller the fake panel's resources belong to and each module's
 * resource.
 */
const owner = "ψκ_01";

/** A module as the panel describes it: on, with its resource and its manifest. */
function moduleInfo(id: string, options: SampleOptions): unknown {
  const info = sample({ $ref: "#/components/schemas/ModuleInfo" }, 0, options) as Record<
    string,
    unknown
  >;
  return {
    ...info,
    state: "on",
    resource: owner,
    manifest: manifests[id] ?? { ...(info.manifest as Record<string, unknown>), id },
  };
}

/** The kind whose resources an address of the API is for, by the longest path of a kind it starts with. */
function kindAt(pathname: string): Kind | undefined {
  let found: Kind | undefined;
  for (const kind of kinds) {
    const at = kind.path;
    if (
      (pathname === at || pathname.startsWith(`${at}/`)) &&
      at.length > (found?.path.length ?? 0)
    ) {
      found = kind;
    }
  }
  return found;
}

/** An answer whose resources, and the items of whose list, are of the kind, where its resources belong. */
function ofKind(value: unknown, kind: Kind): unknown {
  if (Array.isArray(value)) {
    return value.map((item) => ofKind(item, kind));
  }
  if (value === null || typeof value !== "object") {
    return value;
  }
  const answer = value as Record<string, unknown>;
  if ("spec" in answer && "scope" in answer && "kind" in answer) {
    return {
      ...answer,
      kind: kind.name,
      scope: kind.scope === "server" ? { level: "server" } : { level: kind.scope, id: owner },
    };
  }
  return Array.isArray(answer.items) ? { ...answer, items: ofKind(answer.items, kind) } : answer;
}

/** A kind as the list of kinds describes it, without its schemas. */
function listed(kind: Kind): Kind {
  const { spec: _spec, status: _status, inputs: _inputs, outputs: _outputs, ...rest } = kind;
  return rest;
}

type Route = (request: Request) => Response | Promise<Response>;

export interface SpecApiOptions {
  /** Answers by method and path, such as "GET /api/v1/version", which take precedence. */
  routes?: Record<string, Route>;
  /** Whether lists and maps hold nothing, as on a panel nobody has used yet. */
  empty?: boolean;
  /** Whether answers hold every optional field too, as on a panel whose every setting is set. */
  full?: boolean;
}

/**
 * An API client that answers every operation of the API document with a
 * value made from its schema, the kinds with the panel's and the modules
 * with their manifests, or from the given routes.
 */
export function specApi({
  routes = {},
  empty = false,
  full = false,
}: SpecApiOptions = {}): ApiClient {
  const options: SampleOptions = { empty, full };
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
        return json({ kinds: kinds.map(listed) });
      }
      const kind = /^\/api\/v1\/kinds\/([^/]+)$/.exec(pathname);
      if (request.method === "GET" && kind) {
        const found = byName.get(decodeURIComponent(kind[1] ?? ""));
        return found ? json(found) : new Response("not found", { status: 404 });
      }
      // A panel nobody has used yet has its modules on all the same.
      if (request.method === "GET" && pathname === "/api/v1/modules") {
        return json({ modules: Object.keys(manifests).map((id) => moduleInfo(id, options)) });
      }
      const module = /^\/api\/v1\/modules\/([^/]+)$/.exec(pathname);
      if (request.method === "GET" && module) {
        return json(moduleInfo(decodeURIComponent(module[1] ?? ""), options));
      }
      const op =
        pathname === "/api/v1/session" ? undefined : operationFor(request.method, pathname);
      if (!op) {
        return new Response("not found", { status: 404 });
      }
      if (!op.answer) {
        return new Response(null, { status: 204 });
      }
      const answer = sample(op.answer, 0, options);
      // The page a cursor asks for is the last, so reading every page ends,
      // and holds nothing more, as the first held the one item there is.
      if (
        new URL(request.url).searchParams.has("cursor") &&
        answer !== null &&
        typeof answer === "object" &&
        "next" in answer
      ) {
        const page = answer as Record<string, unknown>;
        delete page.next;
        for (const [key, value] of Object.entries(page)) {
          if (Array.isArray(value)) {
            page[key] = [];
          }
        }
      }
      const of = request.method === "GET" ? kindAt(pathname) : undefined;
      return json(of ? ofKind(answer, of) : answer);
    },
  });
}
