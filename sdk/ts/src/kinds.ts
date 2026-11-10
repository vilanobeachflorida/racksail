/**
 * The steps a kind's plan may use, all of paths in the add-on's own
 * directory, which the panel's agent carries out.
 */
import { isAbsolute, normalize, sep } from "node:path";

/** The operations a kind's plan may use. */
export const kindOps = ["WriteFile", "EnsureDir", "RemovePath", "ReadFile", "StatPath", "ListDir"] as const;

/** A step of a plan. */
export interface Step {
  op: string;
  title: string;
  input: Record<string, unknown>;
}

const step = (op: string, title: string, input: Record<string, unknown>): Step => ({ op, title, input });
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

/** Returns the problems the panel would find with a plan's steps. */
export function checkSteps(dir: string, steps: Step[]): string[] {
  const root = normalize(dir).replace(/\/+$/, "");
  const problems: string[] = [];
  steps.forEach((s, i) => {
    if (!(kindOps as readonly string[]).includes(s.op)) {
      problems.push(`step ${i + 1} uses ${JSON.stringify(s.op)}, which a kind's plan may not`);
      return;
    }
    const path = String(s.input?.["path"] ?? "");
    const clean = normalize(path).replace(/\/+$/, "");
    if (!isAbsolute(path) || (clean !== root && !clean.startsWith(root + sep))) {
      problems.push(`step ${i + 1} reaches ${JSON.stringify(path)}, outside ${dir}`);
    }
  });
  return problems;
}
