import { screen, waitFor } from "@testing-library/react";
import { createIntl } from "react-intl";
import { expect, it } from "vitest";
import { humanize } from "@/lib/forms/model";
import { availableLocales } from "@/lib/i18n";
import { connectionLimit, LiveClient } from "@/lib/live";
import type { Messages } from "@/lib/messages";
import { pseudoMessage } from "@/lib/pseudo";
import { loadModules, type ModuleId } from "@/modules/registry";
import { hasRest } from "@/modules/types";
import { axeTimeout, axeViolations, testTimeout } from "./axe";
import { type Answers, emptyPanel, emptyPanelKinds } from "./empty-panel";
import { untranslatedText } from "./pseudo";
import { FakeEventSource, renderApp } from "./render";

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

/**
 * The paths of a module's screens, of its settings pages and of the
 * generic screens of its kinds, each once.
 */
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
  // A screen of the module's own wins where it has the path of a generic one.
  return [...new Set([...paths, ...kindScreenPaths(id)])];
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

// The catalogs that hold kinds' words, which the shell loads with every
// screen that shows a kind: each module's entry and rest catalogs, and the
// core's kinds'.
const kindCatalogs = import.meta.glob<Messages>(
  [
    "../modules/*/messages/en.json",
    "../modules/*/messages/rest/en.json",
    "../app/screens/kinds/messages/en.json",
  ],
  { eager: true, import: "default" },
);
const kindWords = new Set(Object.values(kindCatalogs).flatMap((catalog) => Object.keys(catalog)));

interface WordSchema {
  title?: string;
  enum?: unknown[];
  properties?: Record<string, WordSchema>;
  items?: WordSchema;
  oneOf?: WordSchema[];
  anyOf?: WordSchema[];
  allOf?: WordSchema[];
}

/**
 * The English the panel shows for a module's kinds where its catalogs have
 * no words, and only there: a field's schema title or its property name as
 * a sentence, the same for a status field, and a choice's value as it is.
 * A kind's words are optional and the panel's English is their fallback
 * (docs/architecture/internals.md), so its generic screens show these in
 * every language until a catalog names them. A field or choice that has
 * words must show them, as nothing else of its English is let through.
 */
export function kindWordFallbacks(module: string): string[] {
  const out = new Set<string>();
  for (const kind of emptyPanelKinds(module)) {
    const prefix = `${module}.kinds.${kind.name.slice(kind.name.indexOf(".") + 1)}`;
    // Paths are written as the panel's forms and details write them, with
    // [] for a list's items; a status field's choices have no words of
    // their own.
    const walk = (schema: WordSchema | undefined, path: string, part: "fields" | "status") => {
      if (!schema || typeof schema !== "object") {
        return;
      }
      for (const value of schema.enum ?? []) {
        if (part === "status" || !kindWords.has(`${prefix}.values.${path}.${String(value)}`)) {
          out.add(String(value));
        }
      }
      for (const choice of [
        ...(schema.oneOf ?? []),
        ...(schema.anyOf ?? []),
        ...(schema.allOf ?? []),
      ]) {
        walk(choice, path, part);
      }
      if (schema.items) {
        walk(schema.items, `${path}[]`, part);
      }
      for (const [name, property] of Object.entries(schema.properties ?? {})) {
        const at = path === "" ? name : `${path}.${name}`;
        if (!kindWords.has(`${prefix}.${part}.${at}`)) {
          out.add(humanize(name));
          if (property.title) {
            out.add(property.title);
          }
        }
        walk(property, at, part);
      }
    };
    walk(kind.spec as WordSchema, "", "fields");
    walk(kind.status as WordSchema, "", "status");
  }
  return [...out];
}

// How long a screen may take to settle on a machine busy with other
// builds, where loading a screen's code and words alone can take tens of
// seconds. A screen that settles doesn't wait for any of it.
const settleTimeout = 45_000;

/** The time limit of a test of a screen, which settles first and runs axe as many times as given. */
function screenTimeout(axeRuns = 0): number {
  return settleTimeout + (axeRuns > 0 ? axeTimeout(axeRuns) : testTimeout);
}

/**
 * The time left for the waits of a screen's test, which share settleTimeout
 * from the moment it's called, as waitFor's options.
 */
function waitsFrom(): () => { timeout: number } {
  const end = Date.now() + settleTimeout;
  return () => ({ timeout: Math.max(end - Date.now(), 1_000) });
}

/**
 * Waits until the screen at the address shows its title, behind the dialog
 * it opens with if it's a form such as a new zone's, and has nothing left
 * loading, within the time left of the test's waits.
 */
async function settled(left = waitsFrom()): Promise<void> {
  await waitFor(() => {
    expect(
      screen.queryAllByRole("heading", { level: 1, hidden: true }),
      "the screen's title",
    ).not.toHaveLength(0);
  }, left());
  await waitFor(() => {
    expect(document.querySelector("[data-slot=skeleton]"), "a skeleton still loading").toBeNull();
  }, left());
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

// The languages' names for themselves, which a choice of language shows,
// are the browser's Intl's words too.
const languages = availableLocales().map((l) => l.name);

// How a home card says what didn't load, as en-XA shows it: "The apps
// couldn't load", naming what failed, with no full stop, as every card's
// failure reads alike beside the others.
const failedEnding = createIntl({
  locale: "en",
  messages: { ending: pseudoMessage("couldn't load", "en-XA") },
})
  .formatMessage({ id: "ending" })
  .slice(1);

/** The titles of the failures on the screen that don't read as a home card's do. */
function failuresTitledOtherwise(): string[] {
  return shown("[data-slot=error-state]")
    .map((e) => e.firstElementChild?.textContent?.trim() ?? "")
    .filter((title) => !title.endsWith(failedEnding));
}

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

/** The elements of the screen's main part the selector matches, but those nobody can reach. */
function shown(selector: string): Element[] {
  const main = document.querySelector("main");
  return main
    ? [...main.querySelectorAll(selector)].filter((e) => !e.closest("[inert], [hidden]"))
    : [];
}

/**
 * The screen's primary actions, the buttons drawn in the brand's color.
 * Each view has one at most, so the next step is never in doubt; samples
 * that do nothing, such as a theme's preview, are inert and don't count.
 */
function primaryActions(): string[] {
  return shown("[data-slot=button][data-variant=default]").map((b) => b.textContent?.trim() ?? "");
}

/** The error states on the screen that offer no way to try again. */
function errorsWithoutRetry(): string[] {
  return shown("[data-slot=error-state]")
    .filter((e) => e.querySelector("button") === null)
    .map((e) => e.textContent?.trim() ?? "");
}

/**
 * What the screens' failure checks leave answering, by path and query:
 * who is signed in, the kinds there are, which screens need to know what
 * they show, and what the frame shows around and over every screen,
 * add-ons' entries, the jobs running, the version and health, and a
 * network change waiting to be kept. The jobs screen reads the jobs with
 * a query of its own, so its failure is still checked.
 */
const shellReads =
  /^\/api\/v1\/(?:session|kinds(?:\/[^/]+)?|addons\/entries|jobs|version|health|network\/changes\/pending)$/;

export interface ScreenChecks {
  /** Answers given ahead of the empty panel's, by method and path. */
  answers?: Answers;
  /** Text the screens may show that isn't the catalogs', such as kinds' fallbacks. */
  fallbacks?: readonly string[];
  /**
   * Paths whose empty state says what the screen shows before anyone asks
   * for it, such as a search's before it runs, which holds whether the
   * panel answers or not.
   */
  prompts?: readonly string[];
}

/**
 * Declares two tests for each of the paths that render the screen there,
 * in the whole panel and the en-XA pseudo-locale.
 *
 * Against a panel that holds nothing (see emptyPanel), the screen has to
 * show its title, finish loading, meet WCAG 2.2 AA as far as axe can tell
 * without a layout, show no text that skipped the message catalogs but the
 * fallbacks it allows, mark as the current page only links to it, and
 * offer one primary action at most. What a screen shows before anything
 * exists, its empty states and first steps, is what every new server
 * shows.
 *
 * Against a panel whose every answer but the shell's fails, the screen has
 * to keep its title, stop loading, say what failed with Try again beside
 * it, and show no empty state, which would say there's nothing when
 * nobody knows.
 */
export function itChecksEachScreen(
  paths: readonly string[],
  { answers = {}, fallbacks = [], prompts = [] }: ScreenChecks = {},
): void {
  for (const path of paths) {
    it(`${path} shows what it holds accessibly and in the person's words`, {
      timeout: screenTimeout(1),
    }, async () => {
      const { unmount } = renderApp(emptyPanel(answers), path, {
        locale: "en-XA",
        session: null,
      });
      await settled();
      expect(await axeViolations(document, { page: true }), "axe").toEqual([]);
      expect(
        untranslatedText(document.body, [...sizes, ...languages, ...fallbacks]),
        "text outside the catalogs",
      ).toEqual([]);
      expect(elsewhereMarkedCurrent(path), "links marked as the current page").toEqual([]);
      expect(
        primaryActions().length,
        `primary actions: ${primaryActions().join(", ")}`,
      ).toBeLessThan(2);
      unmount();
    });

    it(`${path} says what failed when the panel can't answer`, {
      timeout: screenTimeout(),
    }, async () => {
      const failed = new Set<string>();
      const { unmount } = renderApp(
        emptyPanel(answers, (request, at) => {
          const fails =
            request.method === "GET" && !shellReads.test(at + new URL(request.url).search);
          if (fails) {
            failed.add(at);
          }
          return fails;
        }),
        path,
        { locale: "en-XA", session: null },
      );
      const left = waitsFrom();
      await settled(left);
      if (failed.size > 0) {
        // A list that shows no skeleton while it loads, such as the choices
        // of a select, can fail after the rest of the screen has settled.
        await waitFor(() => {
          expect(
            shown("[data-slot=error-state]").length,
            `what failed, of ${[...failed].join(", ")}`,
          ).toBeGreaterThan(0);
        }, left());
      }
      const unretried = errorsWithoutRetry();
      expect(unretried, `failures without Try again: ${unretried.join("; ")}`).toEqual([]);
      if (!prompts.includes(path)) {
        expect(
          shown("[data-slot=empty-state]").map((e) => e.textContent?.trim()),
          "empty states while nothing loaded",
        ).toEqual([]);
      }
      expect(
        untranslatedText(document.body, [...sizes, ...languages, ...fallbacks]),
        "text outside the catalogs",
      ).toEqual([]);
      unmount();
    });
  }
}

/** The modules among ids that put a card on the home screen. */
export async function modulesWithHomeCards(ids: readonly ModuleId[]): Promise<ModuleId[]> {
  const modules = await loadModules(ids);
  return modules
    .filter((module) => (module.homeCards ?? []).length > 0)
    .map((module) => module.id as ModuleId);
}

/**
 * Declares a test for each module's home card, on the home screen against
 * a panel whose every answer of the module's fails and whose others are an
 * empty panel's: the card has to stop loading and say what failed with Try
 * again beside it, as the rest of the home screen does, rather than count
 * what didn't load as nothing.
 */
export function itChecksHomeCards(ids: readonly ModuleId[]): void {
  for (const id of ids) {
    it(`/ says what failed when the ${id} module can't answer`, {
      timeout: screenTimeout(),
    }, async () => {
      const own = new RegExp(`^/api/v1/${id}/`);
      const failed = new Set<string>();
      const { unmount } = renderApp(
        emptyPanel({}, (request, at) => {
          const fails =
            request.method === "GET" &&
            own.test(at) &&
            !shellReads.test(at + new URL(request.url).search);
          if (fails) {
            failed.add(at);
          }
          return fails;
        }),
        "/",
        { locale: "en-XA", session: null },
      );
      const left = waitsFrom();
      await settled(left);
      if (failed.size > 0) {
        // A list that shows no skeleton while it loads, such as the choices
        // of a select, can fail after the rest of the screen has settled.
        await waitFor(() => {
          expect(
            shown("[data-slot=error-state]").length,
            `what failed, of ${[...failed].join(", ")}`,
          ).toBeGreaterThan(0);
        }, left());
      }
      const unretried = errorsWithoutRetry();
      expect(unretried, `failures without Try again: ${unretried.join("; ")}`).toEqual([]);
      const titled = failuresTitledOtherwise();
      expect(titled, `failures not titled "The … couldn't load": ${titled.join("; ")}`).toEqual([]);
      expect(
        untranslatedText(document.body, [...sizes, ...languages]),
        "text outside the catalogs",
      ).toEqual([]);
      unmount();
    });
  }
}

/**
 * The streams the home screen follows with every module on: the shell's
 * and the cards', notices of resources and the timeline over one each,
 * however many cards pick them by kind or type.
 */
const homeScreenStreams = [
  "/api/v1/addons/entries/stream",
  "/api/v1/events/stream",
  "/api/v1/inbox/stream",
  "/api/v1/monitoring/stream",
  "/api/v1/resources/stream",
];

/**
 * Declares a test of the streams the home screen follows with every
 * module's card on it. Over HTTP/1.1 the live client keeps only four open,
 * so the browser has connections left for its requests, and has the
 * subscribers of the others read their data again every so often, which
 * costs requests of its own: a stream the home screen adds is one more
 * that may wait, so it's added to homeScreenStreams on purpose. The screen
 * still loads with the client keeping to that limit, some of its streams
 * waiting.
 */
export function itLeavesTheHomeScreenConnections(): void {
  it("/ follows only the streams it shares, and loads with some of them waiting", {
    timeout: screenTimeout(),
  }, async () => {
    const asked = new Set<string>();
    const everyStream = new LiveClient({
      open: (url) => {
        asked.add(url);
        return new FakeEventSource(url) as unknown as EventSource;
      },
      maxConnections: Number.POSITIVE_INFINITY,
    });
    const first = renderApp(emptyPanel(), "/", { session: null, live: everyStream });
    const left = waitsFrom();
    await settled(left);
    // Some streams open once what they follow has loaded, such as the inbox.
    await waitFor(() => {
      expect(
        [...asked].sort(),
        "the streams the home screen follows; one it adds belongs in homeScreenStreams",
      ).toEqual(homeScreenStreams);
    }, left());
    first.unmount();

    const sources: FakeEventSource[] = [];
    let most = 0;
    // jsdom serves the page without TLS, so the client keeps to HTTP/1.1's limit.
    const limited = new LiveClient({
      open: (url) => {
        const source = new FakeEventSource(url);
        sources.push(source);
        most = Math.max(most, sources.filter((s) => !s.closed).length);
        return source as unknown as EventSource;
      },
    });
    const { unmount } = renderApp(emptyPanel(), "/", { session: null, live: limited });
    await settled(left);
    expect(most, "streams open at once").toBeLessThanOrEqual(connectionLimit("http/1.1"));
    unmount();
  });
}
