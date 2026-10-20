import type { IntlShape } from "react-intl";
import type { ChangeRequest } from "@/app/screens/changes/api";
import type {
  DnsRecord,
  Finding,
  ImportedRecord,
  LintRecord,
  RecordType,
  Scope,
  TemplateRecord,
  Zone,
} from "./api";
import { ownerLabel } from "./api";

/** The record types a zone can have, in the order the editor offers them. */
export const recordTypes: readonly RecordType[] = [
  "A",
  "AAAA",
  "CNAME",
  "ALIAS",
  "MX",
  "TXT",
  "SRV",
  "CAA",
  "NS",
  "PTR",
  "TLSA",
  "HTTPS",
  "SVCB",
  "DS",
];

/** Whether text names a record type a zone can have. */
export function isRecordType(type: string): type is RecordType {
  return (recordTypes as readonly string[]).includes(type);
}

/** Values of each type as a zone file writes them, for the editor's placeholders. */
export const valueExamples: Readonly<Record<RecordType, string>> = {
  A: "203.0.113.10",
  AAAA: "2001:db8::10",
  CNAME: "example.com",
  ALIAS: "lb.example.net",
  MX: "10 mail.example.com",
  TXT: "v=spf1 mx -all",
  SRV: "10 5 5060 sip.example.com",
  CAA: '0 issue "letsencrypt.org"',
  NS: "ns1.example.net",
  PTR: "host.example.com",
  TLSA: "3 1 1 2a3f4c…",
  HTTPS: '1 . alpn="h2,h3"',
  SVCB: '1 svc.example.com alpn="h2"',
  DS: "12345 13 2 2a3f4c…",
};

/** The TTLs the editor offers, in seconds; any other can be typed. */
export const ttlChoices: readonly number[] = [60, 300, 900, 1800, 3600, 14400, 43200, 86400];

/** The zone's own name, as records name it. */
export const apex = "@";

/** A record as the editor has it: saved, changed, added or marked for deletion. */
export interface DraftRecord {
  /** Unique in the editor: the record's ID, or new: and a number for one added. */
  key: string;
  /** The saved record's ID. */
  id?: string;
  revision?: number;
  name: string;
  type: RecordType;
  /** Undefined for the zone's TTL. */
  ttl?: number;
  value: string;
  comment?: string;
  /** The resource that keeps the record, when another module does; the editor leaves it alone. */
  owner?: string;
  /** Marked for deletion with the next change. */
  deleted?: boolean;
}

/** A name as records write it: relative to the zone, without the final dot, in lowercase. */
export function relativeName(input: string, zone: string): string {
  const name = input.trim().toLowerCase().replace(/\.+$/, "");
  const origin = zone.toLowerCase();
  if (name === "" || name === apex || name === origin) {
    return apex;
  }
  if (name.endsWith(`.${origin}`)) {
    return name.slice(0, -(origin.length + 1));
  }
  return name;
}

/** A record's fully qualified name. */
export function fqdn(name: string, zone: string): string {
  return name === apex || name === "" ? zone : `${name}.${zone}`;
}

const typeOrder = new Map(recordTypes.map((t, i) => [t, i]));

/** Orders records as a zone reads best: the zone's own name first, then by name, type and value. */
export function compareRecords(
  a: Pick<DraftRecord, "name" | "type" | "value">,
  b: Pick<DraftRecord, "name" | "type" | "value">,
): number {
  if (a.name !== b.name) {
    if (a.name === apex) {
      return -1;
    }
    if (b.name === apex) {
      return 1;
    }
    // By labels from the zone down, so mail sits beside _dmarc.mail's parent.
    const la = a.name.split(".").reverse().join(".");
    const lb = b.name.split(".").reverse().join(".");
    return la < lb ? -1 : la > lb ? 1 : 0;
  }
  if (a.type !== b.type) {
    return (typeOrder.get(a.type) ?? 99) - (typeOrder.get(b.type) ?? 99);
  }
  return a.value < b.value ? -1 : a.value > b.value ? 1 : 0;
}

/** The editor's rows for a zone's saved records. */
export function draftOf(records: readonly DnsRecord[]): DraftRecord[] {
  return records
    .filter((r) => !r.deletedAt)
    .map((r) => {
      const owner = r.labels?.[ownerLabel];
      return {
        key: r.id,
        id: r.id,
        revision: r.revision,
        name: r.spec.name,
        type: r.spec.type,
        value: r.spec.value,
        ...(r.spec.ttl ? { ttl: r.spec.ttl } : {}),
        ...(r.spec.comment ? { comment: r.spec.comment } : {}),
        ...(owner ? { owner } : {}),
      };
    })
    .sort(compareRecords);
}

/**
 * The TTL a zone's records have when they set none: the zone's own, or the
 * server's default, which the zone's status reports once it is served.
 */
export function zoneTTL(zone: Pick<Zone, "spec" | "status">): number {
  return zone.spec.ttl || zone.status?.ttl || 3600;
}

/** A row with another TTL, or the zone's when there is none. */
export function withTTL(row: DraftRecord, ttl: number | undefined): DraftRecord {
  const next = { ...row };
  if (ttl) {
    next.ttl = ttl;
  } else {
    delete next.ttl;
  }
  return next;
}

/** Whether a row says something other than its saved record. */
export function rowChanged(row: DraftRecord, saved: DnsRecord | undefined): boolean {
  if (!saved) {
    return true;
  }
  return (
    row.name !== saved.spec.name ||
    row.type !== saved.spec.type ||
    row.value.trim() !== saved.spec.value ||
    (row.ttl ?? 0) !== (saved.spec.ttl ?? 0) ||
    (row.comment ?? "") !== (saved.spec.comment ?? "")
  );
}

/** What a row would become. */
function specOf(row: DraftRecord, zone: string) {
  return {
    zone,
    name: row.name,
    type: row.type,
    value: row.value.trim(),
    ...(row.ttl ? { ttl: row.ttl } : {}),
    ...(row.comment?.trim() ? { comment: row.comment.trim() } : {}),
  };
}

/**
 * The changes the editor's rows make to a zone's saved records, as one
 * change set: rows marked for deletion first, then rows changed, then rows
 * added. Each change is checked against the zone as the ones before it
 * leave it, so a CNAME deleted makes room for the address that replaces it.
 */
export function recordChanges(
  zone: Pick<Zone, "id" | "scope">,
  saved: readonly DnsRecord[],
  rows: readonly DraftRecord[],
): ChangeRequest[] {
  const byId = new Map(saved.map((r) => [r.id, r]));
  const scope = zone.scope as Scope;
  const deletes: ChangeRequest[] = [];
  const updates: ChangeRequest[] = [];
  const creates: ChangeRequest[] = [];
  for (const row of rows) {
    const before = row.id ? byId.get(row.id) : undefined;
    if (row.deleted) {
      if (before) {
        deletes.push({
          op: "delete",
          kind: "dns.record",
          id: before.id,
          revision: before.revision,
        });
      }
      continue;
    }
    if (!before) {
      creates.push({ op: "create", kind: "dns.record", scope, spec: specOf(row, zone.id) });
    } else if (rowChanged(row, before)) {
      updates.push({
        op: "update",
        kind: "dns.record",
        id: before.id,
        revision: before.revision,
        spec: specOf(row, zone.id),
      });
    }
  }
  return [...deletes, ...updates, ...creates];
}

/** How many of each sort of change the rows make. */
export function pendingCounts(saved: readonly DnsRecord[], rows: readonly DraftRecord[]) {
  const byId = new Map(saved.map((r) => [r.id, r]));
  let added = 0;
  let changed = 0;
  let deleted = 0;
  for (const row of rows) {
    const before = row.id ? byId.get(row.id) : undefined;
    if (row.deleted) {
      deleted += before ? 1 : 0;
    } else if (!before) {
      added++;
    } else if (rowChanged(row, before)) {
      changed++;
    }
  }
  return { added, changed, deleted, total: added + changed + deleted };
}

/** The rows as the linter checks them, the deleted ones left out. */
export function lintInput(rows: readonly DraftRecord[]): LintRecord[] {
  return rows
    .filter((r) => !r.deleted)
    .map((r) => ({
      key: r.key,
      name: r.name,
      type: r.type,
      value: r.value.trim(),
      ...(r.ttl ? { ttl: r.ttl } : {}),
    }));
}

/** Findings by the row they are about, and those about the zone itself. */
export function findingsByRow(findings: readonly Finding[]): {
  rows: Map<string, Finding[]>;
  zone: Finding[];
  errors: number;
  warnings: number;
} {
  const rows = new Map<string, Finding[]>();
  const zone: Finding[] = [];
  let errors = 0;
  let warnings = 0;
  for (const f of findings) {
    if (f.severity === "error") {
      errors++;
    } else {
      warnings++;
    }
    if (f.record) {
      rows.set(f.record, [...(rows.get(f.record) ?? []), f]);
    } else {
      zone.push(f);
    }
  }
  return { rows, zone, errors, warnings };
}

/** The lint codes the screens have words for; others show the panel's English. */
export const lintCodes = [
  "bad_name",
  "name_too_long",
  "bad_value",
  "duplicate",
  "cname_apex",
  "cname_conflict",
  "cname_loop",
  "alias_conflict",
  "ns_apex",
  "ds_apex",
  "ds_without_delegation",
  "spf_multiple",
  "dmarc_name",
  "caa_tag",
  "mx_null",
  "occluded",
  "ttl_mismatch",
  "dangling",
  "target_cname",
  "target_no_address",
  "ns_no_address",
] as const;

/** A finding in the person's language, with the panel's English for codes the catalog lacks. */
export function findingText(intl: IntlShape, finding: Finding): string {
  const id = `dns.lint.${finding.code}`;
  if (!Object.hasOwn(intl.messages, id)) {
    return finding.message;
  }
  return intl.formatMessage(
    { id },
    { name: finding.name, type: finding.type ?? "", ...(finding.params ?? {}) },
  );
}

/** A record a template or an import adds, as it would be in the zone. */
export interface PlannedRecord {
  name: string;
  type: RecordType;
  value: string;
  ttl?: number;
}

/** Whether a zone has a record already, by name, type and value. */
export function hasRecord(rows: readonly DraftRecord[], r: PlannedRecord): boolean {
  const value = r.value.trim().toLowerCase();
  return rows.some(
    (row) =>
      !row.deleted &&
      row.name === r.name &&
      row.type === r.type &&
      row.value.trim().toLowerCase() === value,
  );
}

/** The records an import read, as the editor would show them. */
export function importedRows(records: readonly ImportedRecord[]): PlannedRecord[] {
  return records.map((r) => ({
    name: r.name,
    type: r.type,
    value: r.value,
    ...(r.ttl ? { ttl: r.ttl } : {}),
  }));
}

/** An input of a catalog recipe, as the templates dialog asks for it. */
export interface TemplateInput {
  name: string;
  type: string;
  label: string;
  description?: string;
  required: boolean;
  pattern?: string;
  defaultValue?: string;
  options?: { value: string; label: string }[];
}

/** What a template's recipe holds that the dialog uses. */
export interface TemplateRecipe {
  /** The input that takes the zone. */
  zoneInput: string | null;
  inputs: TemplateInput[];
  records: { name: string; type: string; value: string; ttl?: number }[];
}

const isRecord = (v: unknown): v is Record<string, unknown> =>
  typeof v === "object" && v !== null && !Array.isArray(v);
const text = (v: unknown): string | undefined => (typeof v === "string" ? v : undefined);

/**
 * Reads a DNS template's recipe: its inputs, the one that takes a zone,
 * and the records it creates. A recipe the panel serves has been checked
 * against the recipe schema; anything else in it is left out.
 */
export function readTemplate(recipe: unknown): TemplateRecipe {
  const out: TemplateRecipe = { zoneInput: null, inputs: [], records: [] };
  if (!isRecord(recipe)) {
    return out;
  }
  for (const raw of Array.isArray(recipe.inputs) ? recipe.inputs : []) {
    if (!isRecord(raw) || !text(raw.name) || !text(raw.type)) {
      continue;
    }
    if (raw.type === "resource" && raw.kind === "dns.zone") {
      out.zoneInput ??= raw.name as string;
      continue;
    }
    const options = Array.isArray(raw.options)
      ? raw.options
          .filter(isRecord)
          .map((o) => ({ value: String(o.value), label: String(o.label) }))
      : undefined;
    const pattern = text(raw.pattern);
    const description = text(raw.description);
    out.inputs.push({
      name: raw.name as string,
      type: raw.type as string,
      label: text(raw.label) ?? (raw.name as string),
      required: raw.required === true,
      ...(description ? { description } : {}),
      ...(pattern ? { pattern } : {}),
      ...(raw.default !== undefined ? { defaultValue: String(raw.default) } : {}),
      ...(options?.length ? { options } : {}),
    });
  }
  for (const raw of Array.isArray(recipe.resources) ? recipe.resources : []) {
    if (!isRecord(raw) || raw.kind !== "dns.record" || !isRecord(raw.spec)) {
      continue;
    }
    const spec = raw.spec;
    const ttl = typeof spec.ttl === "number" ? spec.ttl : undefined;
    out.records.push({
      name: text(spec.name) ?? apex,
      type: text(spec.type) ?? "",
      value: text(spec.value) ?? "",
      ...(ttl ? { ttl } : {}),
    });
  }
  return out;
}

/** A template value with its inputs filled in, as the recipe engine fills them. */
export function fillTemplate(value: string, inputs: Readonly<Record<string, string>>): string {
  return value.replace(/\$\{inputs\.([a-zA-Z0-9]+)\}/g, (whole, name: string) =>
    Object.hasOwn(inputs, name) ? (inputs[name] ?? "") : whole,
  );
}

/** Whether a value a template input was given fits it. */
export function templateInputValid(input: TemplateInput, value: string): boolean {
  if (value === "") {
    return !input.required;
  }
  if (input.pattern) {
    try {
      return new RegExp(`^(?:${input.pattern})$`).test(value);
    } catch {
      return true;
    }
  }
  return true;
}

/** A DS record's parts, as registrars ask for them. */
export interface DSParts {
  keyTag: number;
  algorithm: number;
  digestType: number;
  digest: string;
}

/** Splits a DS record as a zone file writes it: key tag, algorithm, digest type and digest. */
export function parseDS(ds: string): DSParts | null {
  const [tag, algorithm, digestType, ...digest] = ds.trim().split(/\s+/);
  const n = (s: string | undefined) => (s && /^\d+$/.test(s) ? Number(s) : Number.NaN);
  const parts = { keyTag: n(tag), algorithm: n(algorithm), digestType: n(digestType) };
  if (Object.values(parts).some(Number.isNaN) || digest.length === 0) {
    return null;
  }
  return { ...parts, digest: digest.join("").toUpperCase() };
}

/** DNSSEC algorithms by number, as registrars list them. */
export const algorithmNames: Readonly<Record<number, string>> = {
  8: "RSASHA256",
  10: "RSASHA512",
  13: "ECDSAP256SHA256",
  14: "ECDSAP384SHA384",
  15: "ED25519",
  16: "ED448",
};

/** DS digest types by number. */
export const digestNames: Readonly<Record<number, string>> = {
  1: "SHA-1",
  2: "SHA-256",
  4: "SHA-384",
};

/** Whether a zone's name is a reverse zone's. */
export function isReverseZone(name: string): boolean {
  return /\.(in-addr|ip6)\.arpa$/i.test(name);
}

/** Whether text looks like a domain name a zone can have. */
export function validZoneName(input: string): boolean {
  const name = input.trim().toLowerCase().replace(/\.$/, "");
  if (name.length < 3 || name.length > 253 || !name.includes(".")) {
    return false;
  }
  return name
    .split(".")
    .every((label) => /^(?:[a-z0-9_](?:[a-z0-9_-]{0,61}[a-z0-9_])?)$/.test(label));
}

/** A zone's name as the API takes it. */
export function cleanZoneName(input: string): string {
  return input.trim().toLowerCase().replace(/\.$/, "");
}

/**
 * Whether text is an IPv4 or IPv6 address block a reverse zone can be made
 * for: whole octets or nibbles, or an IPv4 block smaller than a /24 that
 * starts where such a block starts, whose zone is classless.
 */
export function validBlock(input: string): boolean {
  const [address, bits] = input.trim().split("/");
  if (!address || !bits || !/^\d+$/.test(bits)) {
    return false;
  }
  const prefix = Number(bits);
  if (address.includes(":")) {
    return prefix > 0 && prefix <= 124 && prefix % 4 === 0;
  }
  const octets = address.split(".");
  if (octets.length !== 4 || !octets.every((o) => /^\d{1,3}$/.test(o) && Number(o) <= 255)) {
    return false;
  }
  if (prefix === 8 || prefix === 16 || prefix === 24) {
    return true;
  }
  return prefix > 24 && prefix <= 32 && Number(octets[3]) % 2 ** (32 - prefix) === 0;
}

/** Whether a valid block is an IPv4 block smaller than a /24, whose reverse zone is classless. */
export function classlessBlock(input: string): boolean {
  const [address, bits] = input.trim().split("/");
  return validBlock(input) && !address?.includes(":") && Number(bits) > 24;
}

/** The name RFC 2317 suggests for a classless block's zone, as the panel names it unless told otherwise. */
export function classlessZone(input: string): string {
  const [address = "", bits = ""] = input.trim().split("/");
  const [a, b, c, d] = address.split(".");
  return `${d}-${bits}.${c}.${b}.${a}.in-addr.arpa`;
}

/** Splits text into the addresses or names it lists, one per line or separated by commas. */
export function splitList(input: string): string[] {
  return input
    .split(/[\s,]+/)
    .map((s) => s.trim())
    .filter((s) => s !== "");
}

/** A zone's state, for its dot: signed and served, waiting, or in trouble. */
export function zoneHealth(
  zone: Pick<Zone, "status" | "deletedAt">,
): "ok" | "warning" | "error" | "pending" {
  const phase = zone.status?.phase ?? "pending";
  if (zone.deletedAt || phase === "deleting" || phase === "pending" || phase === "applying") {
    return "pending";
  }
  if (phase === "failed") {
    return "error";
  }
  if (phase === "degraded" || zone.status?.dnssec?.waiting) {
    return "warning";
  }
  return "ok";
}

/** Who a resource belongs to, as the API writes it for a list's scope filter. */
export function scopeParam(scope: Scope): string {
  return scope.level === "server" ? "server" : `${scope.level}:${scope.id ?? ""}`;
}

/** The records new zones get when the settings name none, as the server has them. */
export const defaultTemplate: readonly TemplateRecord[] = [
  { name: apex, type: "A", value: "{ipv4}" },
  { name: apex, type: "AAAA", value: "{ipv6}" },
  { name: "www", type: "CNAME", value: "{zone}" },
];

/** The records a settings template makes, with their placeholders, for the default records editor. */
export function templateRows(records: readonly TemplateRecord[] | null | undefined): DraftRecord[] {
  return (records ?? []).map((r, i) => ({
    key: `template:${i}`,
    name: r.name,
    type: r.type,
    value: r.value,
    ...(r.ttl ? { ttl: r.ttl } : {}),
  }));
}

/** The default records as the settings keep them. */
export function templateRecords(rows: readonly DraftRecord[]): TemplateRecord[] {
  return rows
    .filter((r) => !r.deleted && r.value.trim() !== "")
    .map((r) => ({
      name: r.name || apex,
      type: r.type,
      value: r.value.trim(),
      ...(r.ttl ? { ttl: r.ttl } : {}),
    }));
}

let nextRow = 0;

/** A key for a row added in the editor. */
export function newRowKey(): string {
  nextRow++;
  return `new:${nextRow}`;
}

/** How many bytes a TSIG key of each algorithm has: as many as its hash makes. */
const tsigKeyBytes: Readonly<Record<string, number>> = {
  "hmac-md5": 16,
  "hmac-sha1": 20,
  "hmac-sha224": 28,
  "hmac-sha256": 32,
  "hmac-sha384": 48,
  "hmac-sha512": 64,
};

/** A new random TSIG key for an algorithm, in base64 as name servers write them. */
export function newTSIGKey(algorithm: string): string {
  const bytes = new Uint8Array(tsigKeyBytes[algorithm] ?? 32);
  crypto.getRandomValues(bytes);
  let text = "";
  for (const b of bytes) {
    text += String.fromCharCode(b);
  }
  return btoa(text);
}
