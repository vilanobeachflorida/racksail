import { readFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { loadMessages } from "@/lib/i18n";
import { loadModules, type ModuleId, moduleIds } from "@/modules/registry";
import { fakeApi, json, renderShell } from "@/test/render";
import type { ModuleState } from "./modules";
import { railWidth } from "./rail";

// Every bundled module, as a panel with all of them on shows them.
const modules = await loadModules();
const messages = await loadMessages("en", moduleIds);

// The modules the All-in-one profile turns on, which the setup wizard
// offers first.
const allInOne: ModuleId[] = [
  "network",
  "web",
  "hosting",
  "databases",
  "dns",
  "mail",
  "containers",
  "vms",
  "storage",
  "shares",
  "marketplace",
  "backups",
  "monitoring",
  "files",
  "performance",
  "automations",
];

const api = fakeApi({
  "GET /api/v1/jobs": () => json({ jobs: [] }),
  "GET /api/v1/events": () => json({ events: [] }),
});

async function rail(states: Partial<Record<ModuleId, ModuleState>> | null = null) {
  renderShell({ modules, messages, api, states, path: "/nowhere" });
  return screen.findByRole("navigation", { name: "Main" });
}

const name = (id: ModuleId) => {
  const module = modules.find((m) => m.id === id);
  return messages[module?.name.id ?? ""] as string;
};

/** The module each of the rail's links belongs to, in order, leaving out the panel's own. */
function linkModules(nav: HTMLElement): string[] {
  return within(nav)
    .getAllByRole("link")
    .map((link) => (link.getAttribute("href") ?? "").split("/")[1] ?? "")
    .filter((first): first is ModuleId => (moduleIds as readonly string[]).includes(first));
}

// Inter's advance widths at weight 500, an active entry's, in thousandths
// of the font's size, as Chromium lays them out: kerning moves the labels'
// words less than half a pixel from their sum.
const advances: Record<string, number> = {
  ...{ A: 709, B: 657, C: 734, D: 722, E: 603, F: 589, G: 748, H: 744, I: 273, J: 575 },
  ...{ K: 688, L: 565, M: 913, N: 756, O: 767, P: 642, Q: 769, R: 648, S: 646, T: 653 },
  ...{ U: 740, V: 709, W: 1003, X: 701, Y: 696, Z: 641, a: 568, b: 618, c: 577, d: 618 },
  ...{ e: 587, f: 379, g: 619, h: 602, i: 252, j: 252, k: 559, l: 252, m: 888, n: 601 },
  ...{ o: 604, p: 618, q: 618, r: 387, s: 539, t: 340, u: 602, v: 575, w: 829, x: 557 },
  ...{ y: 575, z: 559, 0: 645, 1: 415, 2: 616, 3: 627, 4: 656, 5: 603, 6: 630, 7: 571 },
  ...{ 8: 629, 9: 630, "-": 463, "'": 313, "&": 653, "/": 370, "(": 369, ")": 369 },
  ...{ ".": 303, ",": 303 },
};

// What a scroll bar may take of the rail: none, since it draws none.
const scrollBar = 0;

const themeCSS = readFileSync(
  join(dirname(fileURLToPath(import.meta.url)), "../design/theme.css"),
  "utf8",
);

/** A spacing utility's length in pixels, such as px-1's, or p-2's for want of it. */
function spacing(element: Element, ...utilities: string[]): number {
  for (const utility of utilities) {
    const found = new RegExp(`(?:^|\\s)${utility}-([\\d.]+)(?:\\s|$)`).exec(element.className);
    if (found) {
      return Number(found[1]) * 4;
    }
  }
  return 0;
}

describe("the rail", () => {
  it("keeps each module's entries together, in the panel's order of modules", async () => {
    const nav = await rail(
      Object.fromEntries(moduleIds.map((id) => [id, allInOne.includes(id) ? "on" : "off"])),
    );
    const order = linkModules(nav);
    const runs = order.filter((id, i) => id !== order[i - 1]);
    // Each module comes once, as one run of entries, in the registry's order.
    expect(runs).toEqual(allInOne);
    // Sites, the panel's main object, comes right after the network.
    const labels = within(nav)
      .getAllByRole("link")
      .map((link) => link.textContent);
    expect(labels.slice(0, 3)).toEqual(["Home", "Network", "Sites"]);
  });

  it("names every entry once, so no two links read the same", async () => {
    const nav = await rail();
    const labels = within(nav)
      .getAllByRole("link")
      .map((link) => link.textContent);
    expect(labels.length).toBeGreaterThan(50);
    expect(labels.filter((label, i) => labels.indexOf(label) !== i)).toEqual([]);
  });

  it("lists a module's several entries apart, named for the module", async () => {
    const nav = await rail();
    const databases = within(nav).getByRole("list", { name: name("databases") });
    expect(
      within(databases)
        .getAllByRole("link")
        .map((link) => [link.textContent, link.getAttribute("href")]),
    ).toEqual([
      ["Databases", "/databases"],
      ["Database servers", "/databases/servers"],
      ["All databases", "/databases/databases"],
      ["Database users", "/databases/users"],
    ]);
    for (const id of moduleIds) {
      const entries = modules.find((m) => m.id === id)?.nav ?? [];
      const list = within(nav).queryByRole("list", { name: name(id) });
      if (entries.length > 1) {
        expect(list, `${id} has a list of its own`).not.toBeNull();
        expect(within(list as HTMLElement).getAllByRole("link")).toHaveLength(entries.length);
      } else {
        expect(list, `${id}'s one entry stands alone`).toBeNull();
      }
    }
  });

  it("wraps labels between their words and never scrolls sideways", async () => {
    const nav = await rail();
    // Layout can't be measured here, so this holds the classes that keep a
    // word whole where it fits, and a longer one from being cut off or
    // widening the rail; the browser suite measures the words themselves.
    expect(nav).toHaveClass(railWidth);
    const list = within(nav).getAllByRole("list")[0] as HTMLElement;
    expect(list).toHaveClass("overflow-y-auto", "overflow-x-hidden", "scroll-fade");
    for (const link of within(nav).getAllByRole("link")) {
      const label = link.querySelector("span") as HTMLElement;
      expect(label).toHaveClass("w-full", "break-words");
      // Breaking anywhere or hyphenating would split words that fit on a
      // line of their own.
      expect(label.className).not.toMatch(
        /line-clamp|truncate|wrap-anywhere|break-all|hyphens-auto/,
      );
    }
  });

  it("is wide enough for each word of every bundled module's labels", async () => {
    const nav = await rail();
    const links = within(nav).getAllByRole("link");
    const text = Number(/--rs-text-xs:\s*([\d.]+)rem/.exec(themeCSS)?.[1]) * 16;
    const room =
      spacing(nav, "w") -
      2 * spacing(nav, "px", "p") -
      2 * spacing(links[0] as HTMLElement, "px", "p") -
      scrollBar;
    expect(text).toBeGreaterThan(10);
    expect(room).toBeGreaterThan(40);
    const widest = Math.max(...Object.values(advances));
    const width = (word: string) =>
      ([...word].reduce((sum, c) => sum + (advances[c] ?? widest), 0) * text) / 1000;
    // A label may break after a hyphen it has, as in Wake-on-LAN.
    const words = links.flatMap((link) => (link.textContent ?? "").split(/\s+|(?<=-)/));
    expect(words).toContain("Performance");
    expect(words.filter((word) => width(word) + 1 > room)).toEqual([]);
  });

  it("shows the names of modules' lists on the phone's menu", async () => {
    const user = userEvent.setup();
    await rail();
    await user.click(screen.getByRole("button", { name: "Open the menu" }));
    const sheet = await screen.findByRole("dialog", { name: "Racksail" });
    const nav = within(sheet).getByRole("navigation", { name: "Main" });
    const storage = within(nav).getByRole("list", { name: name("storage") });
    const heading = document.getElementById(storage.getAttribute("aria-labelledby") ?? "");
    expect(heading).toHaveTextContent(name("storage"));
    expect(heading).not.toHaveClass("sr-only");
  });
});
