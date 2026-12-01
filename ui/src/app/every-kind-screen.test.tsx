import { describe, expect, it } from "vitest";
import { kinds } from "@/test/spec-api";
import { actionScreens, kindForms, kindScreens, sweep, sweepTimeout } from "@/test/sweep";

/*
 * The generic screens of every kind the UI hints don't hide, in the en-XA
 * pseudo-locale against the panel test/spec-api.ts makes, which describes
 * the kinds as the binary does, with their schemas, hints and English:
 * every kind's list and resource, and the list of the kinds of each module
 * without a first screen, with each tab, disclosure, menu, select and
 * dialog they open, each with every word from a message catalog. Their
 * forms have a sweep of their own, every-kind-form.test.tsx.
 */

const forms = new Set(kindForms);

describe("every kind's screens in the pseudo-locale", () => {
  it("covers every kind the screens show, its forms and its actions", () => {
    const shown = kinds.filter((kind) => !kind.ui.hidden);
    expect(shown.length).toBeGreaterThan(80);
    expect(kindScreens.length).toBeGreaterThan(shown.length * 3);
    expect(kindForms.length).toBeGreaterThan(shown.length);
    expect(actionScreens.length).toBeGreaterThan(shown.length);
  });

  it.each(kindScreens.filter((path) => !forms.has(path)))(
    "%s shows, with every word from a catalog",
    { timeout: sweepTimeout },
    async (path) => {
      expect(await sweep(path, { open: true })).toEqual([]);
    },
  );
});
