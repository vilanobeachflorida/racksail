/**
 * The steps a kind's plan may use, all of paths in the add-on's own
 * directory, which the panel's agent carries out.
 */
import type { JSONObject, Step } from "./protocol.ts";
import { isObject } from "./protocol.ts";

/** The operations a kind's plan may use. */
export const kindOps = ["WriteFile", "EnsureDir", "RemovePath", "ReadFile", "StatPath", "ListDir"] as const;

const step = (op: string, title: string, input: JSONObject): Step => ({ op, title, input });
const octal = (mode: number) => mode.toString(8).padStart(4, "0");

/** A step that writes a file with the permission bits mode. */
export function writeFile(title: string, path: string, content: string | Uint8Array, mode = 0o644): Step {
  return step("WriteFile", title, { path, mode: octal(mode), content: Buffer.from(content).toString("base64") });
}

/** A step that makes a directory, and its parents with parents. */
export function ensureDir(title: string, path: string, mode = 0o755, parents = false): Step {
  return step("EnsureDir", title, { path, mode: octal(mode), parents });
}

/** A step that removes a file, or a directory with everything in it when recursive. */
export function removePath(title: string, path: string, recursive = false): Step {
  return step("RemovePath", title, { path, recursive });
}

/** A step that reads a file, whose contents apply finds in the step's output. */
export function readFile(title: string, path: string): Step {
  return step("ReadFile", title, { path });
}

/** A step that says whether a path exists. */
export function statPath(title: string, path: string): Step {
  return step("StatPath", title, { path });
}

/** A step that lists a directory. */
export function listDir(title: string, path: string): Step {
  return step("ListDir", title, { path });
}

/**
 * Returns the shortest spelling of a slash-separated path, as Go's
 * path.Clean writes it, which is the only spelling of a step's path the
 * panel takes.
 */
export function cleanPath(p: string): string {
  if (p === "") return ".";
  const rooted = p.startsWith("/");
  const out: string[] = [];
  for (const part of p.split("/")) {
    if (part === "" || part === ".") continue;
    if (part === "..") {
      if (out.length && out[out.length - 1] !== "..") out.pop();
      else if (!rooted) out.push("..");
      continue;
    }
    out.push(part);
  }
  const joined = out.join("/");
  return rooted ? "/" + joined : joined || ".";
}

/**
 * Returns the problems the panel would find with a plan's steps: an
 * operation a plan may not use, a path outside the add-on's directory or
 * not written plainly, such as with a trailing slash or .., and files given
 * an owner, since everything a plan writes belongs to root.
 */
export function checkSteps(dir: string, steps: readonly unknown[]): string[] {
  const root = cleanPath(dir);
  const inside = root.replace(/\/+$/, "") + "/";
  const problems: string[] = [];
  steps.forEach((s, i) => {
    const op = isObject(s) ? s["op"] : s;
    if (!isObject(s) || typeof op !== "string" || !(kindOps as readonly string[]).includes(op)) {
      problems.push(`step ${i + 1} uses ${JSON.stringify(op ?? null)}, which a kind's plan may not`);
      return;
    }
    const input = isObject(s["input"]) ? s["input"] : {};
    const path = input["path"] ?? "";
    if (typeof path !== "string" || !path.startsWith("/") || path !== cleanPath(path) || (path !== root && !path.startsWith(inside))) {
      problems.push(`step ${i + 1} reaches ${JSON.stringify(path)}, outside ${dir}`);
      return;
    }
    const owner = input["owner"];
    if (owner !== undefined && owner !== null && owner !== "" && !(isObject(owner) && !Object.keys(owner).length)) {
      problems.push(`step ${i + 1} gives ${JSON.stringify(path)} an owner; what a kind's plan writes belongs to root`);
    }
  });
  return problems;
}
