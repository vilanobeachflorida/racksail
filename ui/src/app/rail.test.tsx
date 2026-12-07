import { screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { loadMessages } from "@/lib/i18n";
import { loadModules, type ModuleId, moduleIds } from "@/modules/registry";
import { fakeApi, json, renderShell } from "@/test/render";
import type { ModuleState } from "./modules";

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

  it("wraps labels whole and never scrolls sideways", async () => {
    const nav = await rail();
    // Layout can't be measured here, so this holds the classes that keep a
    // long word from being cut off or widening the rail.
    const list = within(nav).getAllByRole("list")[0] as HTMLElement;
    expect(list).toHaveClass("overflow-y-auto", "overflow-x-hidden");
    for (const link of within(nav).getAllByRole("link")) {
      const label = link.querySelector("span") as HTMLElement;
      expect(label).toHaveClass("w-full", "wrap-anywhere");
      expect(label.className).not.toMatch(/line-clamp|truncate/);
    }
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
