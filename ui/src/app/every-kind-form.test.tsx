import { describe, expect, it } from "vitest";
import { actionScreens, kindForms, sweep, sweepTimeout } from "@/test/sweep";

/*
 * The generic forms of every kind the UI hints don't hide, in the en-XA
 * pseudo-locale against the panel test/spec-api.ts makes: every kind's new
 * and edit forms, with each disclosure, menu, select and dialog they open,
 * and the dialog of each of its actions, deleting among them, which
 * ?action= opens, each with every word from a message catalog.
 */

describe("every kind's forms in the pseudo-locale", () => {
  it.each(kindForms)(
    "%s shows, with every word from a catalog",
    { timeout: sweepTimeout },
    async (path) => {
      expect(await sweep(path, { open: true })).toEqual([]);
    },
  );

  it.each(actionScreens)(
    "%s opens, with every word from a catalog",
    { timeout: sweepTimeout },
    async (path) => {
      expect(await sweep(path)).toEqual([]);
    },
  );
});
