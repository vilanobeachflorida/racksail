import { screen, waitFor } from "@testing-library/react";
import { expect, it } from "vitest";
import { humanize } from "@/lib/forms/model";
import { loadModules, type ModuleId } from "@/modules/registry";
import { hasRest } from "@/modules/types";
import { axeTimeout, axeViolations } from "./axe";
import { type Answers, emptyPanel, emptyPanelKinds } from "./empty-panel";
import { untranslatedText } from "./pseudo";
import { renderApp } from "./render";

/** The ID every parameter of a screen's path gets: a TypeID, as the panel's are. */
export const sampleId = "item_01k70000000000000000000001";

/**
 * A route's path with its parameters given: $param takes sampleId and an
 * optional {-$param} segment is left out, as a link to the screen's first
 * tab does.
 */
export function concretePath(path: string): string {
  const out = path
    .replace(/\/\{-\$[^}]+\}/g, "")
    .replace(/\$[A-Za-z]\w*/g, sampleId)
    .replace(/\/$/, "");
  return out === "" ? "/" : out;
}

/** The paths of a module's screens and of its settings pages, each once. */
export async function moduleScreenPaths(id: ModuleId): Promise<string[]> {
  const [module] = await loadModules([id]);
  if (!module) {
    return [];
  }
  const rest = hasRest(module) ? (await module.rest()).default : module;
  const paths = [
    ...(module.routes ?? []).map((route) => `/${id}${concretePath(route.path)}`.replace(/\/$/, "")),
    ...(rest.settings ?? []).map((page) => `/settings/${id}/${page.id}`),
  ];
  // A module without a first screen of its own lists its kinds there.
  if (!(module.routes ?? []).some((route) => route.path === "/" || route.path === "")) {
    paths.unshift(`/${id}`);
  }
  return [...new Set(paths)];
}

/**
 * The generic screens of a module's kinds: each kind's list, its new
 * resource's form when it can be made, and a resource with its form.
 */
export function kindScreenPaths(module: string): string[] {
  return emptyPanelKinds(module).flatMap(({ plural, creatable }) => [
    `/${module}/${plural}`,
    ...(creatable ? [`/${module}/${plural}/new`] : []),
    `/${module}/${plural}/${sampleId}`,
    `/${module}/${plural}/${sampleId}/edit`,
  ]);
}

/**
 * The English the panel names the fields of a module's kinds with when its
 * catalogs have no words for them: their property names as sentences. A
 * kind's words are optional, as the panel's English is their fallback, so
 * its generic screens show these in every language until it has them.
 */
export function kindFieldFallbacks(module: string): string[] {
  const names = new Set<string>();
  const walk = (schema: unknown) => {
    if (Array.isArray(schema)) {
      schema.forEach(walk);
      return;
    }
    if (schema === null || typeof schema !== "object") {
      return;
    }
    for (const [key, value] of Object.entries(schema)) {
      if (key === "properties" && value !== null && typeof value === "object") {
        for (const [name, property] of Object.entries(value)) {
          names.add(humanize(name));
          walk(property);
        }
      } else if (key !== "default" && key !== "const" && key !== "enum") {
        walk(value);
      }
    }
  };
  for (const kind of emptyPanelKinds(module)) {
    walk(kind.spec);
    walk(kind.status);
  }
  return [...names];
}

/**
 * Waits until the screen at the address shows its title, behind the dialog
 * it opens with if it's a form such as a new zone's, and has nothing left
 * loading.
 */
async function settled(): Promise<void> {
  await screen.findAllByRole("heading", { level: 1, hidden: true });
  await waitFor(() => {
    expect(document.querySelector("[data-slot=skeleton]")).toBeNull();
  });
}

// Sizes in decimal units are the browser's Intl's words, as the panel's
// formatters write them, and an empty panel's sizes are its least.
const sizes = ["byte", "kilobyte", "megabyte", "gigabyte", "terabyte", "petabyte"].flatMap((unit) =>
  [unit, `${unit}-per-second`].flatMap((u) =>
    [0, 1].map((value) =>
      new Intl.NumberFormat("en-XA", { style: "unit", unit: u, unitDisplay: "short" }).format(
        value,
      ),
    ),
  ),
);

/**
 * Links in the screen marked as the page you're on that lead elsewhere:
 * outside navigation, such as a link back to a list from one of its
 * items, and in navigation, all but one, as a section's first link is
 * when another of its sections is open. Screen readers say "current page"
 * of each. A navigation's one link to the section the page is in is how
 * the section shows it's open.
 */
function elsewhereMarkedCurrent(path: string): string[] {
  const here = path.replace(/\/$/, "");
  const marked = [...document.querySelectorAll<HTMLAnchorElement>("main a[aria-current=page]")];
  const elsewhere = (a: HTMLAnchorElement) =>
    new URL(a.href, "http://panel.test").pathname.replace(/\/$/, "") !== here;
  const navs = new Map<Element, HTMLAnchorElement[]>();
  const out: HTMLAnchorElement[] = [];
  for (const a of marked) {
    const nav = a.closest("nav");
    if (nav) {
      navs.set(nav, [...(navs.get(nav) ?? []), a]);
    } else if (elsewhere(a)) {
      out.push(a);
    }
  }
  for (const links of navs.values()) {
    if (links.length > 1) {
      out.push(...links.filter(elsewhere));
    }
  }
  return out.map((a) => `${a.textContent?.trim()} (${a.getAttribute("href")})`);
}

/**
 * Declares a test for each of the paths that renders the screen there, in
 * the whole panel, against a panel that holds nothing (see emptyPanel), in
 * the en-XA pseudo-locale: the screen has to show its title, finish
 * loading, meet WCAG 2.2 AA as far as axe can tell without a layout, show
 * no text that skipped the message catalogs but the fallbacks it allows,
 * and mark as the current page only links to it. What a screen shows
 * before anything exists, its empty states and first steps, is what every
 * new server shows.
 */
export function itChecksEachScreen(
  paths: readonly string[],
  answers: Answers = {},
  fallbacks: readonly string[] = [],
): void {
  for (const path of paths) {
    it(`${path} shows what it holds accessibly and in the person's words`, {
      timeout: axeTimeout(1),
    }, async () => {
      const { unmount } = renderApp(emptyPanel(answers), path, {
        locale: "en-XA",
        session: null,
      });
      await settled();
      expect(await axeViolations(document, { page: true }), "axe").toEqual([]);
      expect(
        untranslatedText(document.body, [...sizes, ...fallbacks]),
        "text outside the catalogs",
      ).toEqual([]);
      expect(elsewhereMarkedCurrent(path), "links marked as the current page").toEqual([]);
      unmount();
    });
  }
}
