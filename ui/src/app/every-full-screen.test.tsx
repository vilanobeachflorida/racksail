import { describe, expect, it } from "vitest";
import { kindScreens, routerScreens, settingsScreens, sweep, sweepTimeout } from "@/test/sweep";

/*
 * Every screen, every module's settings page and every kind's generic
 * screens on a panel whose answers hold every optional field, in the en-XA
 * pseudo-locale: what a screen shows only once something is set, such as
 * a pending change, a failure's details or a setting's value, must show
 * too, with every word from a message catalog.
 */

describe("every screen with everything set", () => {
  it.each([...routerScreens, ...settingsScreens, ...kindScreens])(
    "%s shows, with every word from a catalog",
    { timeout: sweepTimeout },
    async (path) => {
      expect(await sweep(path, { full: true })).toEqual([]);
    },
  );
});
