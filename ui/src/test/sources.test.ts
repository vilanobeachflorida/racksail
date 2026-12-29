// @vitest-environment node
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";
import { trackedFiles } from "../../scripts/tracked.mjs";

const ui = join(dirname(fileURLToPath(import.meta.url)), "..", "..");

// Bidirectional controls and marks change the order code reads in without
// showing up in it, so sources write them as escapes, such as "\u202E":
// ALM, LRM and RLM, embeddings, overrides and isolates.
const hidden = /[\u061C\u200E\u200F\u202A-\u202E\u2066-\u2069]/;

// Loading shows skeletons, not spinners (docs/architecture/conventions.md):
// nothing spins, and none of the icons drawn to spin is used.
const spinners = [
  /\banimate-spin\b/,
  /import\s*{[^}]*\b(?:Loader|Loader2|LoaderCircle|LoaderPinwheel)\b[^}]*}\s*from\s*"lucide-react"/,
];

// Forms check their fields the panel's way (docs/site/src/content/docs/brand/ui-patterns.md):
// through the design system's Form, which words the browser's checks and
// sums them up, or, for a form made from a schema, its own checks.
const rawForm = /<form[\s>]/;
const formsOfTheirOwn = [
  "src/design/components/ui/form.tsx",
  "src/design/components/schema-form.tsx",
];

// A duration is a transition's as much as an animation's, and a transition
// that names no property moves all of them: classes with one say what moves,
// which is nothing for what only animates.
const unnamedTransitions = (text: string) =>
  (text.match(/"[^"\n]*"/g) ?? []).filter((classes) => {
    const each = classes.slice(1, -1).split(/\s+/);
    return (
      each.some((name) => /^duration-/.test(name)) &&
      !each.some((name) => /^transition(?:-|$)/.test(name))
    );
  });

/** The UI's sources among the files its tools look at (trackedFiles). */
function trackedSources(): string[] {
  return trackedFiles(ui).filter((file) =>
    /\.(?:[cm]?[jt]sx?|json|css|html|svg|webmanifest)$/.test(file),
  );
}

describe("the UI's sources", () => {
  it("have no hidden bidirectional controls", () => {
    const files = trackedSources();
    expect(files).toContain("src/lib/pseudo.ts");
    expect(files.filter((file) => hidden.test(readFileSync(join(ui, file), "utf8")))).toEqual([]);
  });

  it("count every bidirectional control and mark as hidden", () => {
    for (const code of [0x061c, 0x200e, 0x200f, 0x202a, 0x202c, 0x202e, 0x2066, 0x2069]) {
      expect(hidden.test(`a${String.fromCodePoint(code)}b`), code.toString(16)).toBe(true);
    }
    expect(hidden.test("Plain text · with punctuation")).toBe(false);
  });

  it("make forms with the design system's Form", () => {
    const code = trackedSources().filter(
      (file) => /^src\/.*\.tsx$/.test(file) && !/\.test\.tsx$/.test(file),
    );
    expect(code).toContain("src/modules/web/screens/new-site.tsx");
    expect(
      code.filter(
        (file) =>
          !formsOfTheirOwn.includes(file) && rawForm.test(readFileSync(join(ui, file), "utf8")),
      ),
    ).toEqual([]);
    expect(rawForm.test(`<form onSubmit={submit}>`)).toBe(true);
    expect(rawForm.test(`<Form onSubmit={submit}>`)).toBe(false);
  });

  it("show loading with skeletons, not spinners", () => {
    const code = trackedSources().filter(
      (file) => /^src\/.*\.(?:tsx?|css)$/.test(file) && !/\.test\.tsx?$/.test(file),
    );
    expect(code).toContain("src/app/onboarding/checks.tsx");
    expect(
      code.filter((file) => {
        const text = readFileSync(join(ui, file), "utf8");
        return spinners.some((spinner) => spinner.test(text));
      }),
    ).toEqual([]);
    expect(spinners.some((s) => s.test(`<i className="size-4 animate-spin" />`))).toBe(true);
    expect(
      spinners.some((s) => s.test(`import { Check, LoaderCircle } from "lucide-react";`)),
    ).toBe(true);
  });

  it("say what moves wherever they set a duration", () => {
    const code = trackedSources().filter(
      (file) => /^src\/.*\.tsx?$/.test(file) && !/\.test\.tsx?$/.test(file),
    );
    expect(code).toContain("src/design/components/ui/floating.ts");
    expect(
      code.filter((file) => unnamedTransitions(readFileSync(join(ui, file), "utf8")).length > 0),
    ).toEqual([]);
    expect(unnamedTransitions(`className="fixed duration-(--rs-motion-fast) animate-in"`)).toEqual([
      `"fixed duration-(--rs-motion-fast) animate-in"`,
    ]);
    expect(unnamedTransitions(`className="transition-none duration-150 animate-in"`)).toEqual([]);
  });
});
