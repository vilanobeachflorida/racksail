import { type JSONSchema, resolveRef, schemaTypes } from "../schema";

/**
 * How a kind's fields appear on its generated form, as the API describes
 * them next to the kind's JSON Schema (store.UIHints in Go).
 */
export interface FieldHint {
  /** textarea, code, password, select, toggle, size, duration or resource. */
  widget?:
    | "textarea"
    | "code"
    | "password"
    | "select"
    | "toggle"
    | "size"
    | "duration"
    | "resource";
  placeholder?: string;
  advanced?: boolean;
  /** The field holds a secret: its value goes with the change's secrets, never in the spec. */
  sensitive?: boolean;
  /** Can be set on create and is read-only afterwards. */
  createOnly?: boolean;
  order?: number;
  /** The kind of the resources a resource field names by ID. */
  kind?: string;
}

export interface FieldGroup {
  name: string;
  fields: string[];
  advanced?: boolean;
}

export interface UIHints {
  groups?: FieldGroup[];
  fields?: Record<string, FieldHint>;
}

export type FieldKind =
  | "string"
  | "number"
  | "integer"
  | "boolean"
  // One of the values the schema lists, whatever their type.
  | "enum"
  | "object"
  | "array"
  // What the form has no field for, written as JSON.
  | "json";

/** One field of the form, from one property of the schema. */
export interface FieldNode {
  /** Its path in the value, with dots: tls.mode. */
  path: string;
  key: string;
  schema: JSONSchema;
  kind: FieldKind;
  required: boolean;
  hint: FieldHint;
  /** An object's fields. */
  children?: FieldNode[];
  /** What an array holds. */
  item?: FieldNode;
}

export interface GroupNode {
  /** The group's name from the hints; empty for fields no group names. */
  name: string;
  advanced: boolean;
  fields: FieldNode[];
}

function kindOf(schema: JSONSchema): FieldKind {
  if (schema.enum && schema.enum.length > 0) {
    return "enum";
  }
  const types = schemaTypes(schema).filter((t) => t !== "null");
  const t = types[0];
  switch (t) {
    case "string":
    case "number":
    case "integer":
    case "boolean":
    case "object":
    case "array":
      return types.length === 1 || t !== "object" ? t : "json";
    default:
      return schema.properties ? "object" : "json";
  }
}

function join(base: string, key: string): string {
  return base === "" ? key : `${base}.${key}`;
}

/**
 * Builds the field tree of a schema, following $refs, ordered by the hints
 * then the schema. refs are the $refs it is inside: a schema inside itself,
 * such as a message's digest of messages, is edited as JSON.
 */
export function buildField(
  schema: JSONSchema,
  root: JSONSchema,
  hints: UIHints,
  path: string,
  key: string,
  required: boolean,
  depth = 0,
  refs: readonly string[] = [],
): FieldNode {
  const ref = schema.$ref;
  const inside = ref !== undefined && refs.includes(ref);
  const within = ref === undefined ? refs : [...refs, ref];
  const s = resolveRef(schema, root);
  const kind = depth > 8 || inside ? "json" : kindOf(s);
  const node: FieldNode = {
    path,
    key,
    schema: s,
    kind,
    required,
    // Hints name a field by its path through lists as through objects, as
    // indexes do: grants.database is the database of each of the grants,
    // and a list's hint is its items' too.
    hint: hints.fields?.[path.replaceAll("[]", "")] ?? {},
  };
  if (kind === "object" && s.properties) {
    const requiredKeys = new Set(s.required ?? []);
    node.children = Object.entries(s.properties)
      .map(([k, child]) =>
        buildField(child, root, hints, join(path, k), k, requiredKeys.has(k), depth + 1, within),
      )
      .filter((f) => !f.schema.readOnly)
      .sort((a, b) => (a.hint.order ?? 0) - (b.hint.order ?? 0));
  }
  if (kind === "array" && s.items) {
    node.item = buildField(s.items, root, hints, `${path}[]`, key, false, depth + 1, within);
  }
  return node;
}

/**
 * The form's groups: one per group the hints name, in their order, then
 * the fields no group names, and advanced groups and fields last.
 */
export function buildForm(
  schema: JSONSchema,
  hints: UIHints = {},
  root: JSONSchema = schema,
): GroupNode[] {
  const top = buildField(schema, root, hints, "", "", true);
  const fields = top.children ?? [];
  const byPath = new Map(fields.map((f) => [f.path, f]));
  const placed = new Set<string>();
  const groups: GroupNode[] = [];
  for (const g of hints.groups ?? []) {
    const members = g.fields
      .map((p) => byPath.get(p))
      .filter((f): f is FieldNode => f !== undefined);
    for (const f of members) {
      placed.add(f.path);
    }
    if (members.length > 0) {
      groups.push({ name: g.name, advanced: g.advanced ?? false, fields: members });
    }
  }
  const rest = fields.filter((f) => !placed.has(f.path));
  const basic = rest.filter((f) => !f.hint.advanced);
  const advanced = rest.filter((f) => f.hint.advanced);
  const out: GroupNode[] = [];
  if (basic.length > 0) {
    out.push({ name: "", advanced: false, fields: basic });
  }
  out.push(...groups.filter((g) => !g.advanced));
  out.push(...groups.filter((g) => g.advanced));
  if (advanced.length > 0) {
    out.push({ name: "", advanced: true, fields: advanced });
  }
  return out;
}

/**
 * The value a schema starts with: its default, or for objects the defaults
 * of their properties. Fields without a default stay unset, and so do
 * read-only ones: the form shows no field for them, and the server, which
 * sets them, may take one sent from outside as an attempt to set it.
 */
export function defaultValue(schema: JSONSchema, root: JSONSchema, depth = 0): unknown {
  const s = resolveRef(schema, root);
  if (s.default !== undefined) {
    return structuredClone(s.default);
  }
  if (depth < 8 && s.properties && schemaTypes(s).includes("object")) {
    const out: Record<string, unknown> = {};
    for (const [k, child] of Object.entries(s.properties)) {
      if (resolveRef(child, root).readOnly) {
        continue;
      }
      const v = defaultValue(child, root, depth + 1);
      if (v !== undefined) {
        out[k] = v;
      }
    }
    return out;
  }
  return undefined;
}

/**
 * The value without the optional objects nobody filled in that can't be
 * empty, such as an owner left empty, which would otherwise ask for its
 * required fields and reach the server as an empty object. An empty object
 * whose fields are all optional is a value of its own and stays.
 */
export function withoutEmptyObjects(
  schema: JSONSchema,
  value: unknown,
  root: JSONSchema,
  depth = 0,
): unknown {
  let s: JSONSchema;
  try {
    s = resolveRef(schema, root);
  } catch {
    return value;
  }
  if (
    depth > 8 ||
    !s.properties ||
    value === null ||
    typeof value !== "object" ||
    Array.isArray(value)
  ) {
    return value;
  }
  const required = new Set(s.required ?? []);
  const out: Record<string, unknown> = {};
  for (const [key, v] of Object.entries(value)) {
    const child = s.properties[key];
    const next = child ? withoutEmptyObjects(child, v, root, depth + 1) : v;
    const empty =
      next !== null &&
      typeof next === "object" &&
      !Array.isArray(next) &&
      Object.keys(next).length === 0;
    if (!(empty && !required.has(key) && child && needsFields(child, root))) {
      out[key] = next;
    }
  }
  return out;
}

/** Whether an object's schema requires fields, so that it can't be empty. */
function needsFields(schema: JSONSchema, root: JSONSchema): boolean {
  try {
    return (resolveRef(schema, root).required ?? []).length > 0;
  } catch {
    return false;
  }
}

/** Splits a path like spec.domains[0] into keys and indexes. */
export function parsePath(path: string): (string | number)[] {
  const parts: (string | number)[] = [];
  for (const piece of path.split(".")) {
    const match = /^([^[\]]*)((?:\[\d+\])*)$/.exec(piece);
    if (!match) {
      parts.push(piece);
      continue;
    }
    if (match[1]) {
      parts.push(match[1]);
    }
    for (const index of (match[2] ?? "").matchAll(/\[(\d+)\]/g)) {
      parts.push(Number(index[1]));
    }
  }
  return parts;
}

/** The value at a path, or undefined. */
export function getAt(value: unknown, path: string): unknown {
  let current = value;
  for (const part of parsePath(path)) {
    if (current === null || typeof current !== "object") {
      return undefined;
    }
    current = (current as Record<string | number, unknown>)[part];
  }
  return current;
}

/**
 * A copy of value with the path set; undefined removes the key, so unset
 * fields don't reach the server as empty strings.
 */
export function setAt(value: unknown, path: string, next: unknown): unknown {
  const parts = parsePath(path);
  const write = (current: unknown, i: number): unknown => {
    const part = parts[i];
    if (part === undefined) {
      return next;
    }
    if (typeof part === "number") {
      const list = Array.isArray(current) ? [...current] : [];
      list[part] = write(list[part], i + 1);
      return list;
    }
    const obj =
      current && typeof current === "object" && !Array.isArray(current)
        ? { ...(current as object) }
        : {};
    const child = write((obj as Record<string, unknown>)[part], i + 1);
    if (child === undefined) {
      delete (obj as Record<string, unknown>)[part];
    } else {
      (obj as Record<string, unknown>)[part] = child;
    }
    return obj;
  };
  return write(value, 0);
}

/**
 * How English writes the words that property names spell in small letters:
 * abbreviations in capitals and units as they're written, so a label made
 * from a name reads "Vendor ID" and "Upload KiB" rather than "Vendor id".
 */
const spellings: Record<string, string> = {
  ...Object.fromEntries(
    (
      "ai api b2 cidr cors cpu css dhcp dkim dmarc dns dnssec ftp gid gpu hsts html http https imap " +
      "iommu ip iso json jwt lan ldap lvm mac mtu mx nat nfs ntp numa oidc os pci php pop3 ra raid ram " +
      "rps s3 sftp smb smtp soa spf sql ssd ssh ssl sso tcp tls totp tpm tsig ttl udp uefi ui uid ups " +
      "uri url usb utc vlan vm vpn waf wan yaml zfs"
    )
      .split(" ")
      .map((w) => [w, w.toUpperCase()]),
  ),
  ids: "IDs",
  id: "ID",
  io: "I/O",
  ips: "IPs",
  ipv4: "IPv4",
  ipv6: "IPv6",
  nvme: "NVMe",
  sha256: "SHA-256",
  uris: "URIs",
  urls: "URLs",
  vms: "VMs",
  kb: "KB",
  mb: "MB",
  gb: "GB",
  tb: "TB",
  kib: "KiB",
  mib: "MiB",
  gib: "GiB",
  tib: "TiB",
  kbps: "kbps",
  mbps: "Mbps",
  gbps: "Gbps",
};

/** A property name as a label when the schema has no title: tlsMode becomes "TLS mode". */
export function humanize(key: string): string {
  const words = key
    .replace(/([a-z0-9])([A-Z])/g, "$1 $2")
    // Splitting at capitals splits KiB, MiB and the like in two.
    .replace(/\b([KMGT]i) B\b/g, "$1B")
    .replace(/[_-]+/g, " ")
    .trim()
    .toLowerCase()
    .split(/\s+/)
    .map((w) => (Object.hasOwn(spellings, w) ? spellings[w] : w))
    .join(" ");
  return words.charAt(0).toUpperCase() + words.slice(1);
}

/** Whether a value counts as filled in for a required field: present and not empty text. */
export function isFilled(value: unknown): boolean {
  return value !== undefined && value !== null && value !== "";
}
