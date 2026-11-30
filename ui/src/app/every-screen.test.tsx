import { screen, waitFor } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { createAppRouter } from "@/app/router";
import { availableLocales } from "@/lib/i18n";
import { pseudoMessage } from "@/lib/pseudo";
import { loadModules } from "@/modules/registry";
import { hasRest } from "@/modules/types";
import { untranslatedText } from "@/test/pseudo";
import { renderApp, testQueryClient } from "@/test/render";
import { formattedValues, latinData, specApi } from "@/test/spec-api";
import shell from "./messages/en.json";

/*
 * Every screen the router has, and every module's settings page, in the
 * en-XA pseudo-locale against a panel made from the API document, with one
 * resource of each kind: each must show, rather than fail, wait for ever
 * or not be found, with every word from a message catalog. The data is in
 * Greek, so Latin letters outside a message's brackets were written into
 * the code. Add-ons' screens, which come with add-ons, and the generic
 * screens of a kind, which app/screens/pseudo.test.tsx shows, are left
 * out.
 */

const modules = await loadModules();
const routes = Object.keys(createAppRouter(modules, testQueryClient()).routesByPath);
const settings: string[] = [];
for (const module of modules) {
  const rest = hasRest(module) ? (await module.rest()).default : module;
  for (const page of rest.settings ?? []) {
    settings.push(`/settings/${module.id}/${page.id}`);
  }
}

/** A screen's address with an ID in Greek for each of its parameters. */
const address = (route: string) => route.replace(/\/\$$/, "/").replace(/\$\w+/g, "ψκ_01");
const generic = /\$(module|plural|addon)\b/;
const paths = [...routes.filter((r) => !generic.test(r)).map(address), ...settings];

const notFound = pseudoMessage(shell["app.notFound.title"], "en-XA");

// What isn't the catalogs' to translate: the browser's words in the
// locale for the data's dates and numbers, the languages' names for
// themselves, and the data shown as it is.
const formatted = [
  ...formattedValues("en-XA"),
  ...availableLocales().map((l) => l.name),
  ...latinData,
];

const loading = "[data-slot='skeleton'], [aria-busy='true']";

/** Waits until the screen's code, words and data have loaded and it shows them. */
async function shown() {
  for (const settle of [0, 100]) {
    await new Promise((resolve) => setTimeout(resolve, settle));
    await waitFor(
      () => {
        const main = document.querySelector("main");
        const dialog = document.querySelector("[role='dialog']");
        expect(
          main?.textContent?.trim() || dialog?.textContent?.trim(),
          "nothing shows",
        ).toBeTruthy();
        expect(document.querySelector(loading), "it is still loading").toBeNull();
      },
      { timeout: 5000 },
    );
  }
}

describe("every screen in the pseudo-locale", () => {
  it("covers the router's screens and the modules' settings", () => {
    expect(paths.length).toBeGreaterThan(200);
    expect(settings.length).toBeGreaterThan(15);
  });

  it.each(paths)("%s shows, with every word from a catalog", async (path) => {
    const { unmount } = renderApp(specApi(), path, { locale: "en-XA" });
    try {
      await shown();
      const failed = [...document.querySelectorAll("[data-slot='error-state']")];
      expect(failed.map((e) => e.textContent)).toEqual([]);
      const headings = screen.queryAllByRole("heading", { level: 1, hidden: true });
      expect(headings.map((h) => h.textContent)).not.toContain(notFound);
      expect(untranslatedText(document.body, formatted)).toEqual([]);
    } finally {
      unmount();
    }
  });
});
