import { describe, expect, it } from "vitest";
import { routerScreens, settingsScreens, sweep, sweepTimeout } from "@/test/sweep";

/*
 * Every screen the router has, and every module's settings page, in the
 * en-XA pseudo-locale against the panel test/spec-api.ts makes, with each
 * tab, step of a flow, disclosure, menu, select and dialog it opens: each
 * must show, rather than fail, wait for ever or not be found, with every
 * word from a message catalog. The data is in Greek, so Latin letters outside a message's
 * brackets were written into the code. The generic screens of kinds have
 * sweeps of their own, every-kind-screen.test.tsx and
 * every-kind-form.test.tsx.
 */

describe("every screen in the pseudo-locale", () => {
  it("covers the router's screens and the modules' settings", () => {
    expect(routerScreens.length + settingsScreens.length).toBeGreaterThan(200);
    expect(settingsScreens.length).toBeGreaterThan(15);
    expect(routerScreens.filter((path) => /[{}$]/.test(path))).toEqual([]);
  });

  it.each([...routerScreens, ...settingsScreens])(
    "%s shows, with every word from a catalog",
    { timeout: sweepTimeout },
    async (path) => {
      expect(await sweep(path, { open: true })).toEqual([]);
    },
  );
});
