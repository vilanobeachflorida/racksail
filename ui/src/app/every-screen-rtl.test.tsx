import { describe, expect, it } from "vitest";
import {
  actionScreens,
  kindScreens,
  routerScreens,
  settingsScreens,
  sweep,
  sweepTimeout,
} from "@/test/sweep";

/*
 * The screens every-screen.test.tsx, every-kind-screen.test.tsx and
 * every-kind-form.test.tsx show in en-XA, as they first show, the dialogs
 * of the kinds' actions among them, in ar-XB: the pseudo-locale that lays
 * the panel out right to left, marks every message to read that way and
 * formats dates and numbers as Arabic does. Each must show, with every
 * word from a message catalog and every date and number from the browser.
 */

describe("every screen right to left", () => {
  it.each([...routerScreens, ...settingsScreens, ...kindScreens, ...actionScreens])(
    "%s shows, with every word from a catalog",
    { timeout: sweepTimeout },
    async (path) => {
      expect(await sweep(path, { locale: "ar-XB" })).toEqual([]);
    },
  );
});
