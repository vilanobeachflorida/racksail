/**
 * Writes manifests as YAML without a library: block mappings and sequences,
 * flow sequences for short lists of scalars, and strings plain where YAML
 * 1.1 and 1.2 both read them back as the same strings, as the Go SDK writes
 * them.
 */

// YAML 1.1 and 1.2 read these as something other than strings: booleans,
// null, infinities, and numbers in any base, with underscores, or
// sexagesimal, such as 1:30.
const special = /^(y|n|yes|no|on|off|true|false|null|~|[-+]?\.?(inf|nan))$/i;
const number = /^[-+]?(\.[0-9]+|[0-9][0-9_]*(\.[0-9_]*)?)([eE][-+]?[0-9]+)?$|^0[xXoObB][0-9a-fA-F_]+$|^[0-9]+(:[0-5]?[0-9])+$/;

// Characters YAML takes for line breaks, or a byte order mark, which a
// quoted string holds escaped.
const breaks = new Map([
  ["\u0085", "\\u0085"],
  [" ", "\\u2028"],
  [" ", "\\u2029"],
  ["﻿", "\\ufeff"],
]);

function plain(s: string, inFlow: boolean): boolean {
  if (s === "" || s !== s.trim() || special.test(s) || number.test(s)) return false;
  if ("-?:,[]{}#&*!|>'\"%@`".includes(s[0] ?? "")) return false;
  if (s.includes(": ") || s.includes(" #") || s.endsWith(":")) return false;
  if (inFlow && /[,[\]{}]/.test(s)) return false;
  return ![...s].some((c) => {
    const code = c.codePointAt(0) ?? 0;
    return code < 0x20 || code === 0x7f || breaks.has(c);
  });
}

function quote(s: string): string {
  let out = JSON.stringify(s);
  for (const [c, escaped] of breaks) out = out.replaceAll(c, escaped);
  return out;
}

function scalar(v: unknown, inFlow = false): string {
  if (v === null || v === undefined) return "null";
  if (typeof v === "boolean" || typeof v === "number") return JSON.stringify(v);
  const s = String(v);
  return plain(s, inFlow) ? s : quote(s);
}

const isScalar = (v: unknown) => v === null || typeof v !== "object";
const isEmpty = (v: object) => (Array.isArray(v) ? v.length === 0 : Object.keys(v).length === 0);

function flow(items: unknown[], indent: number): string {
  if (!items.length || !items.every(isScalar)) return "";
  const text = "[" + items.map((i) => scalar(i, true)).join(", ") + "]";
  return indent + text.length < 100 ? text : "";
}

function write(v: object, indent: number, out: string[]): void {
  const pad = " ".repeat(indent);
  if (!Array.isArray(v)) {
    for (const [k, item] of Object.entries(v)) {
      if (item === undefined) continue;
      const key = scalar(k);
      if (isScalar(item)) out.push(`${pad}${key}: ${scalar(item)}`);
      else if (Array.isArray(item) && flow(item, indent)) out.push(`${pad}${key}: ${flow(item, indent)}`);
      else if (isEmpty(item)) out.push(`${pad}${key}: ${Array.isArray(item) ? "[]" : "{}"}`);
      else {
        out.push(`${pad}${key}:`);
        write(item, indent + 2, out);
      }
    }
    return;
  }
  for (const item of v as unknown[]) {
    if (isScalar(item)) out.push(`${pad}- ${scalar(item)}`);
    else if (Array.isArray(item) && flow(item, indent)) out.push(`${pad}- ${flow(item, indent)}`);
    else if (isEmpty(item as object)) out.push(`${pad}- ${Array.isArray(item) ? "[]" : "{}"}`);
    else if (!Array.isArray(item)) {
      const lines: string[] = [];
      write(item as object, indent + 2, lines);
      lines[0] = pad + "- " + (lines[0] ?? "").slice(indent + 2);
      out.push(...lines);
    } else {
      out.push(`${pad}-`);
      write(item, indent + 2, out);
    }
  }
}

/** Returns doc, an object of JSON values, as a YAML document. */
export function dumpYAML(doc: object): string {
  const out: string[] = [];
  write(doc, 0, out);
  return out.join("\n") + "\n";
}
