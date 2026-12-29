// @vitest-environment node
import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { type MessageFormatElement, parse, TYPE } from "@formatjs/icu-messageformat-parser";
import { describe, expect, it } from "vitest";
import { trackedFiles } from "../../scripts/tracked.mjs";

const ui = join(dirname(fileURLToPath(import.meta.url)), "..", "..");

/**
 * The words the voice guide (docs/site/src/content/docs/brand/voice.md)
 * keeps out of the panel, with what it writes instead.
 */
const words: { not: RegExp; write: string }[] = [
  { not: /\b(?:enabl|disabl)(?:e|ed|es|ing)\b/i, write: "turn on, turn off" },
  { not: /\bweb ?sites?\b/i, write: "site" },
  { not: /\bdry[- ]?runs?\b/i, write: "preview" },
  { not: /\be-mails?\b/i, write: "email" },
  { not: /\bsomething went wrong\b/i, write: "what went wrong" },
  { not: /^(?:confirm|submit)$/i, write: "a button that names what it does" },
];

/** Messages that keep one of those words because another system calls a thing that, with why. */
const theirWords: Record<string, string> = {
  "error.migration.unraid_emulated_disk": "Unraid calls a disk it emulates from parity disabled",
  "trust.firefox.trust": "Firefox asks whether to trust the authority to identify websites",
};

/**
 * The English catalogs of the panel, and of the pages the edge answers
 * sites' visitors with itself, by path from ui.
 */
function catalogs(): Map<string, Record<string, string>> {
  const roots: [prefix: string, dir: string][] = [
    ["src", join(ui, "src")],
    ["../internal/edge", join(ui, "..", "internal", "edge")],
  ];
  return new Map(
    roots.flatMap(([prefix, dir]) =>
      trackedFiles(dir)
        .filter((file) => /(?:^|\/)en\.json$/.test(file))
        .map((file): [string, Record<string, string>] => [
          `${prefix}/${file}`,
          JSON.parse(readFileSync(join(dir, file), "utf8")),
        ]),
    ),
  );
}

/**
 * The text of a message people read, one string for each run of it,
 * without the names of its arguments or the keys of its choices.
 */
function readable(elements: MessageFormatElement[]): string[] {
  const out: string[] = [];
  let run = "";
  for (const el of elements) {
    if (el.type === TYPE.literal) {
      run += el.value;
      continue;
    }
    out.push(run);
    run = "";
    if (el.type === TYPE.select || el.type === TYPE.plural) {
      out.push(...Object.values(el.options).flatMap((option) => readable(option.value)));
    } else if (el.type === TYPE.tag) {
      out.push(...readable(el.children));
    }
  }
  out.push(run);
  return out.map((text) => text.trim()).filter((text) => text !== "");
}

/** The words of a message the voice guide has the panel say otherwise, as "word: instead". */
function offWords(message: string): string[] {
  return readable(parse(message)).flatMap((text) =>
    words.flatMap(({ not, write }) => {
      const found = not.exec(text);
      return found ? [`${found[0]}: ${write}`] : [];
    }),
  );
}

describe("the panel's words", () => {
  it("are the voice guide's", () => {
    const all = catalogs();
    expect(all.has("src/app/screens/messages/en.json")).toBe(true);
    expect(all.has("../internal/edge/messages/en.json")).toBe(true);
    const found: string[] = [];
    for (const [file, messages] of all) {
      for (const [id, message] of Object.entries(messages)) {
        if (!(id in theirWords)) {
          found.push(...offWords(message).map((word) => `${file} ${id}: ${word}`));
        }
      }
    }
    expect(found).toEqual([]);
  });

  it("are read without the names of arguments and choices", () => {
    expect(
      offWords("{action, select, enable {Turn on} disable {Turn off} other {{action}}}"),
    ).toEqual([]);
    expect(offWords("{count, plural, one {# website} other {# websites}}")).toEqual([
      "website: site",
      "websites: site",
    ]);
    expect(offWords("Start the dry run of {name}")).toEqual(["dry run: preview"]);
    expect(offWords("Stops sending until it's enabled again")).toEqual([
      "enabled: turn on, turn off",
    ]);
    expect(offWords("Confirm")).toEqual(["Confirm: a button that names what it does"]);
    expect(offWords("Confirm it's you")).toEqual([]);
    expect(offWords("Something went wrong")).toEqual(["Something went wrong: what went wrong"]);
    expect(offWords("What went wrong")).toEqual([]);
    expect(offWords("Send it by e-mail")).toEqual(["e-mail: email"]);
  });

  it("name what a command does with a verb, as they show side by side", () => {
    // The command bar and the home screen's quick actions list every
    // module's commands together, where "New database" read beside "Add a
    // site"; the generic fallback for any kind, "New {kind}", can't pick
    // its article, and stays.
    const command = /\.commands?\.[^.]+$/;
    const found: string[] = [];
    for (const [file, messages] of catalogs()) {
      for (const [id, message] of Object.entries(messages)) {
        if (command.test(id) && /^New\b/.test(message)) {
          found.push(`${file} ${id}: ${message}`);
        }
      }
    }
    expect(found).toEqual([]);
    expect(command.test("mail.commands.newDomain")).toBe(true);
    expect(command.test("databases.command.newDatabase")).toBe(true);
  });

  it("are let off only where another system's word is still in them", () => {
    const all = new Map([...catalogs().values()].flatMap((messages) => Object.entries(messages)));
    for (const id of Object.keys(theirWords)) {
      expect(all.has(id), id).toBe(true);
      expect(offWords(all.get(id) ?? ""), id).not.toEqual([]);
    }
  });
});
