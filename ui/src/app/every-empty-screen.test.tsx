import { describe, expect, it } from "vitest";
import { kindLists, routerScreens, settingsScreens, sweep, sweepTimeout } from "@/test/sweep";

/*
 * Every screen and every kind's list on a panel with nothing in it yet, as
 * the first sign-in finds it, in the en-XA pseudo-locale: each must show,
 * saying what isn't there rather than failing or waiting for ever, with
 * every word from a message catalog.
 */

describe("every screen with nothing in it", () => {
  it.each([...routerScreens, ...settingsScreens, ...kindLists])(
    "%s shows, with every word from a catalog",
    { timeout: sweepTimeout },
    async (path) => {
      expect(await sweep(path, { empty: true })).toEqual([]);
    },
  );
});
