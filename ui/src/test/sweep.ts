import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { expect } from "vitest";
import shell from "@/app/messages/en.json";
import { createAppRouter } from "@/app/router";
import {
  availableLocales,
  defaultLocale,
  loadMessages,
  loadRestMessages,
  loadScreenMessages,
  type ScreenCatalog,
} from "@/lib/i18n";
import { type PseudoLocale, pseudoMessage } from "@/lib/pseudo";
import { loadModules } from "@/modules/registry";
import { hasRest } from "@/modules/types";
import { untranslatedText } from "./pseudo";
import { renderApp, testQueryClient } from "./render";
import { formattedValues, kinds, latinData, specApi, unitNames } from "./spec-api";

/*
 * Every screen of the panel, as the sweeps of app/every-*.test.tsx show
 * them: the router's screens, every module's settings pages, the generic
 * screens of every kind the UI hints don't hide and the dialogs of their
 * actions, against the panel spec-api.ts makes. Add-ons' screens, which
 * come with add-ons, are left out.
 */

const modules = await loadModules();
const routes = Object.keys(createAppRouter(modules, testQueryClient()).routesByPath);

// What screens wait for, loaded once before the first sweep rather than by
// whichever screen comes first: every module's rest and home cards, and
// every catalog. The home screen, which waits for the rest of each module
// with a card, would otherwise pay for all of it alone.
const catalogs: ScreenCatalog[] = ["screens", "inbox", "kinds", "onboarding", "wizard", "stick"];
const ids = modules.map((module) => module.id);
await Promise.all([
  import("@/lib/pseudo"),
  loadMessages(defaultLocale, ids),
  loadRestMessages(defaultLocale, ids),
  ...catalogs.map((catalog) => loadScreenMessages(defaultLocale, catalog)),
  ...modules.flatMap((module) => (module.homeCards ?? []).map((card) => card.card())),
]);

/** A screen's address, with an ID in Greek for each of its parameters and its optional parts left out. */
function address(route: string): string {
  return route
    .replace(/\/\{-\$\w+\}/g, "")
    .replace(/\/\$$/, "/")
    .replace(/\$\w+/g, "ψκ_01");
}

const generic = /\$(module|plural|addon)\b/;

/** The router's own screens, but for the generic ones, which are a kind's, and add-ons'. */
export const routerScreens: readonly string[] = [
  ...new Set(routes.filter((r) => !generic.test(r)).map(address)),
];

const settings: string[] = [];
for (const module of modules) {
  const rest = hasRest(module) ? (await module.rest()).default : module;
  for (const page of rest.settings ?? []) {
    settings.push(`/settings/${module.id}/${page.id}`);
  }
}

/** Every module's settings pages. */
export const settingsScreens: readonly string[] = settings;

const own = new Set([...routerScreens, ...settingsScreens]);
const shown = kinds.filter((kind) => !kind.ui.hidden);
const unless = (paths: string[]) => paths.filter((path) => !own.has(path));

/**
 * The generic screens of every kind the UI hints don't hide, where a
 * module's own screen doesn't take the address: its list, its new and edit
 * forms and its resource, and the list of the kinds of each module without
 * a first screen of its own.
 */
export const kindScreens: readonly string[] = unless([
  ...modules.map((module) => `/${module.id}`),
  ...shown.flatMap((kind) => {
    const list = `/${kind.module}/${kind.plural}`;
    return [list, `${list}/new`, `${list}/ψκ_01`, `${list}/ψκ_01/edit`];
  }),
]);

/** The new and edit forms among the generic screens of kinds. */
export const kindForms: readonly string[] = kindScreens.filter((path) =>
  /\/(new|edit)$/.test(path),
);

/** The lists of the kinds the generic screens show. */
export const kindLists: readonly string[] = unless(
  shown.map((kind) => `/${kind.module}/${kind.plural}`),
);

/**
 * The dialog of every action of every kind whose resource the generic
 * screen shows, which ?action= opens, deleting it among them.
 */
export const actionScreens: readonly string[] = shown
  .filter((kind) => !own.has(`/${kind.module}/${kind.plural}/ψκ_01`))
  .flatMap((kind) =>
    [...(kind.actions ?? []).map((a) => a.name), "delete"].map(
      (action) => `/${kind.module}/${kind.plural}/ψκ_01?action=${action}`,
    ),
  );

// What isn't the catalogs' to translate: the browser's words in the
// locale for the data's dates and numbers, the languages' names for
// themselves, and the data shown as it is.
function formatted(locale: PseudoLocale): string[] {
  return [
    ...formattedValues(locale === "ar-XB" ? "ar" : "en"),
    ...availableLocales().map((l) => l.name),
    ...latinData,
  ];
}

// A busy button is something the panel is doing, such as a capacity test
// it is running, which can outlast any wait: the screen around it has
// settled.
const loading = "[data-slot='skeleton'], [aria-busy='true']:not(button)";

// How long a screen may take to settle on a machine busy with other
// builds, where loading a screen's code and words alone can take tens of
// seconds. A screen that settles doesn't wait for any of it.
const settleTimeout = 45_000;

/** How long a sweep of one screen may take, with what it opens, on a busy machine. */
export const sweepTimeout = 120_000;

/** Where on the screen an element is, by the headings, dialogs and labelled parts around it. */
function whereIs(element: Element): string {
  const parts: string[] = [];
  for (let e: Element | null = element; e && e !== document.body; e = e.parentElement) {
    const heading = e.querySelector(":scope > h1, :scope > h2, :scope > h3, :scope > header h2");
    const name = e.getAttribute("aria-label") ?? heading?.textContent?.trim();
    const role = e.getAttribute("role") ?? (e.tagName === "MAIN" ? "main" : "");
    if (role || name) {
      parts.unshift(`${role || e.tagName.toLowerCase()}${name ? ` ${name.slice(0, 40)}` : ""}`);
    }
  }
  return parts.join(" > ");
}

/** Waits until the screen's code, words and data have loaded and it shows them. */
async function settled(where: string) {
  for (const settle of [0, 100]) {
    await new Promise((resolve) => setTimeout(resolve, settle));
    await waitFor(
      () => {
        const main = document.querySelector("main");
        const dialog = document.querySelector("[role='dialog']");
        expect(
          main?.textContent?.trim() || dialog?.textContent?.trim(),
          `${where}: nothing shows`,
        ).toBeTruthy();
        const busy = document.querySelector(loading);
        expect(busy, `${where}: still loading in ${busy ? whereIs(busy) : ""}`).toBeNull();
      },
      { timeout: settleTimeout },
    );
  }
}

/** What's on screen that shouldn't be: a screen that failed or wasn't found, or words not from a catalog. */
function problems(locale: PseudoLocale): string[] {
  const failed = [...document.querySelectorAll("[data-slot='error-state']")].map(
    (e) => `failed: ${e.textContent}`,
  );
  const notFound = pseudoMessage(shell["app.notFound.title"], locale);
  const lost = screen
    .queryAllByRole("heading", { level: 1, hidden: true })
    .filter((h) => h.textContent === notFound)
    .map(() => "not found");
  const units = unitNames(locale === "ar-XB" ? "ar" : "en");
  return [...failed, ...lost, ...untranslatedText(document.body, formatted(locale), locale, units)];
}

/** Collects what's wrong on a screen, each problem once, with where it first showed. */
class Findings {
  readonly list: string[] = [];
  private readonly seen = new Set<string>();

  constructor(private readonly locale: PseudoLocale) {}

  check(where: string) {
    for (const problem of problems(this.locale)) {
      if (!this.seen.has(problem)) {
        this.seen.add(problem);
        this.list.push(`${where}: ${problem}`);
      }
    }
  }
}

/** A name for what an element opens, to open each kind of thing once. */
function opener(element: Element): string {
  const name = element.getAttribute("aria-label") ?? element.textContent?.trim().slice(0, 40) ?? "";
  return `${element.getAttribute("role") ?? element.tagName.toLowerCase()} ${name}`;
}

// The most disclosures, and the most menus, selects and dialogs, a sweep
// opens on one screen.
const most = 16;

const tabs = "main [role='tab'][aria-selected='false']";
// The steps of a flow that can each be opened, such as the setup wizard's,
// beside the step it marks as the current one.
const currentStep = "main [aria-current='step']";
// What folds content away until it's opened, such as a form's advanced
// settings, which stays open.
const disclosures = "main [aria-expanded='false']:not([aria-haspopup]):not([role='combobox'])";
const popups = "main [aria-haspopup]:not([aria-haspopup='false']), main [role='combobox']";

/** The buttons that open the other steps of the flows on screen. */
function steps(): Element[] {
  return [...document.querySelectorAll(currentStep)].flatMap((current) => [
    ...(current.closest("nav, ol, ul")?.querySelectorAll("button:not([aria-current])") ?? []),
  ]);
}

/**
 * Opens what the screen offers to open, one after the other: each tab it
 * hasn't shown, each step of a flow it can open, each disclosure, and each
 * menu, select and dialog with a trigger that says it opens one, checking
 * what each shows.
 */
async function openEverything(findings: Findings, path: string): Promise<void> {
  // A dialog that stays open keeps what's behind it from being clicked,
  // which isn't for this sweep to find.
  const user = userEvent.setup({ pointerEventsCheck: 0 });
  const tried = new Set(
    [...document.querySelectorAll(`main [role='tab'][aria-selected='true'], ${currentStep}`)].map(
      opener,
    ),
  );
  const next = (selector: string | (() => Element[])) =>
    (typeof selector === "string" ? [...document.querySelectorAll(selector)] : selector()).find(
      (element) =>
        !tried.has(opener(element)) &&
        !element.closest("[role='dialog'], [role='menu'], [role='listbox']") &&
        !(element as HTMLButtonElement).disabled,
    );
  const open = async (element: Element, close: boolean) => {
    const where = `${path}, ${opener(element)}`;
    tried.add(opener(element));
    await user.click(element);
    await settled(where);
    findings.check(where);
    if (close) {
      await user.keyboard("{Escape}");
      await waitFor(() =>
        expect(
          document.querySelector("[role='menu'], [role='listbox'], [role='dialog']"),
        ).toBeNull(),
      ).catch(() => {});
    }
  };
  for (let tab = next(tabs); tab; tab = next(tabs)) {
    await open(tab, false);
  }
  for (let step = next(steps); step; step = next(steps)) {
    await open(step, false);
  }
  for (let count = 0, shut = next(disclosures); shut && count < most; count++) {
    await open(shut, false);
    shut = next(disclosures);
  }
  for (let count = 0, trigger = next(popups); trigger && count < most; count++) {
    await open(trigger, true);
    trigger = next(popups);
  }
}

export interface SweepOptions {
  locale?: PseudoLocale;
  /** Whether lists hold nothing, as on a panel nobody has used yet. */
  empty?: boolean;
  /** Whether answers hold every optional field, so the parts of screens they add show too. */
  full?: boolean;
  /** Whether to open the screen's tabs, the steps of its flows, its disclosures, menus, selects and dialogs too. */
  open?: boolean;
}

/**
 * Shows a screen in a pseudo-locale against the fake panel, and what's
 * wrong with it: it fails, waits for ever or isn't found, or shows words
 * that aren't from a message catalog, as it first shows or once something
 * on it opens.
 */
export async function sweep(
  path: string,
  { locale = "en-XA", empty = false, full = false, open = false }: SweepOptions = {},
): Promise<string[]> {
  const restoreLists = markListWords(locale);
  const { unmount } = renderApp(specApi({ empty, full }), path, { locale });
  try {
    await settled(path);
    const findings = new Findings(locale);
    findings.check(path);
    if (open) {
      await openEverything(findings, path);
    }
    return findings.list;
  } finally {
    unmount();
    restoreLists();
  }
}

/**
 * Marks the words the browser's Intl puts between a list's items, such as
 * its commas and "and", as the pseudo-locale marks messages, while a
 * screen is swept: they are the language's own words, as a date's are, so
 * a separator written into the code still stands out beside them. It
 * returns what puts the Intl back.
 */
function markListWords(locale: PseudoLocale): () => void {
  const list = Intl.ListFormat.prototype;
  const { formatToParts, format } = list;
  const [open, close] = locale === "ar-XB" ? ["\u202E", "\u202C"] : ["[", "]"];
  list.formatToParts = function (items) {
    return formatToParts
      .call(this, items)
      .map((part) =>
        part.type === "literal" ? { ...part, value: `${open}${part.value}${close}` } : part,
      );
  };
  list.format = function (items) {
    return list.formatToParts
      .call(this, items)
      .map((part) => part.value)
      .join("");
  };
  return () => {
    list.formatToParts = formatToParts;
    list.format = format;
  };
}
