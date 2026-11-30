import { describe, expect, it } from "vitest";
import words from "@/app/screens/kinds/messages/en.json";
import { emptyPanelKinds } from "@/test/empty-panel";
import { itChecksEachScreen, kindFieldFallbacks, kindScreenPaths } from "@/test/screens";

// Every kind has the generic screens, which those without screens of their
// own are shown in. The core's catalog names few of its kinds' fields, so
// their names in English, the fallback, may show.
describe("the generic screens of every core kind, on a new server", () => {
  itChecksEachScreen(kindScreenPaths("core"), {}, kindFieldFallbacks("core"));

  it("name every core kind in the core's catalog", () => {
    for (const { name } of emptyPanelKinds("core")) {
      for (const part of ["title", "plural", "noun", "nouns"]) {
        const key = `core.kinds.${name.slice(name.indexOf(".") + 1)}.${part}`;
        expect(Object.hasOwn(words, key), key).toBe(true);
      }
    }
  });
});
