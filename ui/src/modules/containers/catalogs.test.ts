import { parse } from "@formatjs/icu-messageformat-parser";
import { describe, expect, it } from "vitest";

// The module's catalogs: the entry's, which loads with the shell, the
// rest's, which loads after the first screen, the screens' and the home
// card's, which load with them, and the errors', which other languages load.
const catalogs = import.meta.glob<Record<string, string>>(
  ["./messages/*.json", "./messages/*/*.json"],
  { eager: true, import: "default" },
);

describe("the module's catalogs", () => {
  it("are all valid messages", () => {
    const broken: string[] = [];
    for (const [path, catalog] of Object.entries(catalogs)) {
      for (const [id, text] of Object.entries(catalog)) {
        try {
          parse(text, { requiresOtherClause: true });
        } catch (e) {
          broken.push(`${path} ${id}: ${(e as Error).message}`);
        }
      }
    }
    expect(Object.keys(catalogs)).toEqual(
      expect.arrayContaining([
        "./messages/en.json",
        "./messages/rest/en.json",
        "./messages/card/en.json",
        "./messages/errors/en.json",
        "./messages/screens/en.json",
      ]),
    );
    expect(broken).toEqual([]);
  });

  it("share no ids, so what loads later never changes what loaded first", () => {
    const english = Object.entries(catalogs)
      .filter(([path]) => path.endsWith("/en.json"))
      .map(([, catalog]) => Object.keys(catalog));
    const ids = english.flat();
    expect(ids.filter((id, i) => ids.indexOf(id) !== i)).toEqual([]);
  });
});
