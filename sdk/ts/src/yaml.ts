/**
 * Writes manifests as YAML without a library: block mappings and sequences,
 * flow sequences for short lists of scalars, and strings plain where YAML
 * reads them back as the same strings.
 */

const reserved = /^(?:~|null|Null|NULL|true|True|TRUE|false|False|FALSE|yes|Yes|YES|no|No|NO|on|On|ON|off|Off|OFF|y|Y|n|N)$/;
const number = /^[-+]?(?:\.?[0-9][0-9_]*(?:\.[0-9_]*)?(?:[eE][-+]?[0-9]+)?|0x[0-9a-fA-F_]+|0o[0-7_]+|\.inf|\.nan)$/i;

// Characters YAML reads as line breaks or a byte order mark.
const breaks = [0x0a, 0x0d, 0x09, 0x85, 0x2028, 0x2029, 0xfeff].map((c) => String.fromCharCode(c));

function plain(s: string, inFlow: boolean): boolean {
  if (s === "" || s !== s.trim() || reserved.test(s) || number.test(s)) return false;
  const first = s[0] ?? "";
  if (",[]{}#&*!|>'\"%@`".includes(first)) return false;
  if ("-?:".includes(first) && (s.length === 1 || s[1] === " " || first === ":")) return false;
  if (s.includes(": ") || s.includes(" #") || s.endsWith(":") || breaks.some((b) => s.includes(b))) return false;
  if (inFlow && /[,[\]{}]/.test(s)) return false;
  return ![...s].some((c) => c.charCodeAt(0) < 0x20 || c.charCodeAt(0) === 0x7f);
}

function scalar(v: unknown, inFlow = false): string {
  if (v === null || v === undefined) return "null";
  if (typeof v === "boolean" || typeof v === "number") return JSON.stringify(v);
  const s = String(v);
  return plain(s, inFlow) ? s : JSON.stringify(s);
}

const isScalar = (v: unknown) => v === null || typeof v !== "object";

function flow(items: unknown[]): string {
  if (!items.length || !items.every(isScalar)) return "";
  const text = "[" + items.map((i) => scalar(i, true)).join(", ") + "]";
  return text.length < 100 ? text : "";
}

function write(v: unknown, indent: number, out: string[]): void {
  const pad = " ".repeat(indent);
  if (!Array.isArray(v)) {
    for (const [k, item] of Object.entries(v as Record<string, unknown>)) {
      if (item === undefined) continue;
      const key = scalar(k);
      if (isScalar(item)) out.push(`${pad}${key}: ${scalar(item)}`);
      else if (Array.isArray(item) && flow(item)) out.push(`${pad}${key}: ${flow(item)}`);
      else if (Array.isArray(item) ? !item.length : !Object.keys(item as object).length) out.push(`${pad}${key}: ${Array.isArray(item) ? "[]" : "{}"}`);
      else {
        out.push(`${pad}${key}:`);
        write(item, indent + 2, out);
      }
    }
    return;
  }
  for (const item of v) {
    if (isScalar(item)) out.push(`${pad}- ${scalar(item)}`);
    else if (!Array.isArray(item) && Object.keys(item as object).length) {
      const lines: string[] = [];
      write(item, indent + 2, lines);
      lines[0] = pad + "- " + (lines[0] ?? "").slice(indent + 2);
      out.push(...lines);
    } else out.push(`${pad}- ${JSON.stringify(item)}`);
  }
}

/** Returns doc, an object of JSON values, as a YAML document. */
export function dumpYAML(doc: Record<string, unknown>): string {
  const out: string[] = [];
  write(doc, 0, out);
  return out.join("\n") + "\n";
}
