import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it } from "vitest";
import { loadMessages } from "@/lib/i18n";
import { loadModules, type ModuleId, moduleIds } from "@/modules/registry";
import { axeTimeout, axeViolations } from "@/test/axe";
import { fakeApi, json, renderShell } from "@/test/render";
import type { ModuleState } from "./modules";
import { sidebarQuery, sidebarWidth } from "./sidebar";

// Every bundled module, as a panel with all of them on shows them.
const modules = await loadModules();
const messages = await loadMessages("en", moduleIds);

const api = fakeApi({
  "GET /api/v1/jobs": () => json({ jobs: [] }),
  "GET /api/v1/events": () => json({ events: [] }),
});

const realMatchMedia = window.matchMedia;
afterEach(() => {
  window.matchMedia = realMatchMedia;
});

/** Makes the window wide enough for the sidebar. */
function wideWindow() {
  window.matchMedia = (query: string) =>
    ({ ...realMatchMedia(query), matches: query === sidebarQuery }) as MediaQueryList;
}

async function sidebar(
  path = "/nowhere",
  states: Partial<Record<ModuleId, ModuleState>> | null = null,
) {
  const shell = renderShell({ modules, messages, api, states, path });
  return { ...shell, nav: await screen.findByRole("navigation", { name: "Main" }) };
}

const lit = (nav: HTMLElement) =>
  [...nav.querySelectorAll("[data-lit]")].map((link) => link.textContent);

describe("the sidebar", () => {
  it("names every entry once, so no two links read the same", async () => {
    const { nav } = await sidebar();
    // Those that are folded away too.
    const labels = [...nav.querySelectorAll("a")].map((link) => link.textContent);
    expect(labels.length).toBeGreaterThan(50);
    expect(labels.filter((label, i) => labels.indexOf(label) !== i)).toEqual([]);
  });

  it("shows a row for each module and unfolds the one the person is in", async () => {
    const { nav, router } = await sidebar();
    expect(within(nav).queryByRole("link", { name: "Pools" })).not.toBeInTheDocument();
    await act(() => router.navigate({ to: "/storage/pools" }));
    const pages = await within(nav).findByRole("list", { name: "Storage" });
    expect(
      within(pages)
        .getAllByRole("link")
        .map((link) => link.textContent),
    ).toEqual(["Disks", "Pools", "Cache", "Volumes"]);
    // Only the page they are at is lit, not the module's row as well.
    expect(lit(nav)).toEqual(["Pools"]);
    expect(within(nav).getByRole("link", { name: "Pools" })).toHaveAttribute(
      "aria-current",
      "page",
    );
    expect(within(nav).getByRole("link", { name: "Storage" })).not.toHaveAttribute("aria-current");
    // Elsewhere, the row folds again.
    await act(() => router.navigate({ to: "/shares" }));
    await waitFor(() =>
      expect(within(nav).queryByRole("link", { name: "Pools" })).not.toBeInTheDocument(),
    );
    expect(lit(nav)).toEqual(["Shares"]);
  });

  it("keeps an entry lit on the screens below it", async () => {
    const { nav } = await sidebar("/storage/pools/new");
    expect(lit(nav)).toEqual(["Pools"]);
    expect(within(nav).getByRole("link", { name: "Pools" })).toHaveAttribute(
      "aria-current",
      "true",
    );
  });

  it("unfolds a row without leaving the page, and remembers it", async () => {
    const user = userEvent.setup();
    const { nav, router, unmount } = await sidebar();
    const button = within(nav).getByRole("button", { name: "Pages of Databases" });
    expect(button).toHaveAttribute("aria-expanded", "false");
    await user.click(button);
    expect(button).toHaveAttribute("aria-expanded", "true");
    expect(within(nav).getByRole("link", { name: "Database users" })).toBeInTheDocument();
    expect(router.state.location.pathname).toBe("/nowhere");
    unmount();
    const again = await sidebar();
    const databases = within(again.nav).getByRole("list", { name: "Databases" });
    expect(within(databases).getAllByRole("link")).toHaveLength(3);
    await user.click(within(again.nav).getByRole("button", { name: "Pages of Databases" }));
    expect(within(again.nav).queryByRole("list", { name: "Databases" })).not.toBeInTheDocument();
  });

  it("folds the row the person is in until they come back to it", async () => {
    const user = userEvent.setup();
    const { nav, router } = await sidebar("/storage/pools");
    await user.click(within(nav).getByRole("button", { name: "Pages of Storage" }));
    expect(within(nav).queryByRole("link", { name: "Pools" })).not.toBeInTheDocument();
    // The row says where they are while its pages don't show.
    expect(lit(nav)).toContain("Storage");
    await act(() => router.navigate({ to: "/storage/disks" }));
    expect(within(nav).queryByRole("link", { name: "Disks" })).not.toBeInTheDocument();
    await act(() => router.navigate({ to: "/shares" }));
    await act(() => router.navigate({ to: "/storage" }));
    expect(await within(nav).findByRole("link", { name: "Pools" })).toBeInTheDocument();
  });

  it("folds headings away, and remembers it", async () => {
    const user = userEvent.setup();
    const { nav, unmount } = await sidebar("/web");
    const heading = within(nav).getByRole("button", { name: "Web hosting" });
    expect(heading).toHaveAttribute("aria-expanded", "true");
    expect(within(nav).getByRole("list", { name: "Web hosting" })).toBeInTheDocument();
    await user.click(heading);
    expect(heading).toHaveAttribute("aria-expanded", "false");
    expect(within(nav).queryByRole("link", { name: "Sites" })).not.toBeInTheDocument();
    // It shows that the person is somewhere under it.
    expect(heading).toHaveClass("text-foreground");
    unmount();
    const again = await sidebar();
    expect(within(again.nav).queryByRole("link", { name: "Sites" })).not.toBeInTheDocument();
    await user.click(within(again.nav).getByRole("button", { name: "Web hosting" }));
    expect(within(again.nav).getByRole("link", { name: "Sites" })).toBeInTheDocument();
  });

  it("says of a folded heading that the page is under it", async () => {
    const shield = { type: "nav", label: "Site guard", icon: "shield", path: "/overview" };
    const withAddon = fakeApi({
      "GET /api/v1/jobs": () => json({ jobs: [] }),
      "GET /api/v1/events": () => json({ events: [] }),
      "GET /api/v1/addons/entries": () =>
        json({
          entries: [
            { addon: "site-guard", label: "site-guard 1.4.0", point: "ui.nav", ui: shield },
          ],
        }),
    });
    const { router } = renderShell({ modules, messages, api: withAddon, path: "/storage/pools" });
    const nav = await screen.findByRole("navigation", { name: "Main" });
    const heading = (name: string) => within(nav).getByRole("button", { name });
    await within(nav).findByRole("link", { name: "Site guard" });
    await userEvent.click(heading("Storage and files"));
    await userEvent.click(heading("Add-ons"));
    expect(heading("Storage and files")).toHaveClass("text-foreground");
    expect(heading("Add-ons")).toHaveClass("text-muted-foreground");
    await act(() => router.navigate({ to: "/addons/site-guard/overview" }));
    expect(heading("Storage and files")).toHaveClass("text-muted-foreground");
    expect(heading("Add-ons")).toHaveClass("text-foreground");
  });

  it("copes with whatever the browser kept", async () => {
    window.localStorage.setItem("racksail.shell.nav", '{"sections":"system","rows":[4]}');
    const first = await sidebar();
    expect(within(first.nav).getByRole("link", { name: "Monitoring" })).toBeInTheDocument();
    first.unmount();
    window.localStorage.setItem("racksail.shell.nav", "null");
    const second = await sidebar();
    expect(within(second.nav).getByRole("link", { name: "Monitoring" })).toBeInTheDocument();
  });

  it("leaves out headings without anything the person may see", async () => {
    const { nav } = await sidebar(
      "/nowhere",
      Object.fromEntries(moduleIds.map((id) => [id, id === "network" ? "on" : "off"])),
    );
    expect(within(nav).getByRole("button", { name: "System" })).toBeInTheDocument();
    for (const name of ["Storage and files", "Apps", "Web hosting"]) {
      expect(within(nav).queryByRole("button", { name })).not.toBeInTheDocument();
    }
  });

  it("scrolls up and down only and cuts no label short", async () => {
    const { nav } = await sidebar();
    // Layout can't be measured here, so this holds the classes that see to
    // it; the browser suite measures the labels themselves.
    expect(nav).toHaveClass(sidebarWidth, "shrink-0");
    expect(within(nav).getAllByRole("list")[0]).toHaveClass(
      "overflow-y-auto",
      "overflow-x-hidden",
      "scroll-fade",
    );
    for (const label of nav.querySelectorAll("a > span")) {
      expect(label).toHaveClass("min-w-0", "break-words");
      expect(label.className).not.toMatch(/line-clamp|truncate|break-all|hyphens-auto/);
    }
  });

  it("has no problems axe can find", { timeout: axeTimeout(1) }, async () => {
    const { nav } = await sidebar("/storage/pools");
    expect(await axeViolations(nav)).toEqual([]);
  });
});

describe("the button for the navigation", () => {
  it("hides the sidebar in wide windows, and remembers it", async () => {
    wideWindow();
    const user = userEvent.setup();
    const { nav, unmount } = await sidebar();
    const button = screen.getByRole("button", { name: "Hide the sidebar" });
    expect(button).toHaveAttribute("aria-expanded", "true");
    await user.click(button);
    expect(nav).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Show the sidebar" })).toHaveAttribute(
      "aria-expanded",
      "false",
    );
    // The link past the top bar goes to where the navigation can be shown.
    expect(screen.getByRole("link", { name: "Skip to navigation" })).toHaveAttribute(
      "href",
      "#menu-button",
    );
    unmount();
    renderShell({ modules, messages, api, path: "/nowhere" });
    await user.click(await screen.findByRole("button", { name: "Show the sidebar" }));
    expect(screen.getByRole("navigation", { name: "Main" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Skip to navigation" })).toHaveAttribute(
      "href",
      "#navigation",
    );
  });

  it("opens the same list over the page in narrow ones", async () => {
    const user = userEvent.setup();
    await sidebar("/storage/pools");
    await user.click(screen.getByRole("button", { name: "Open the menu" }));
    const sheet = await screen.findByRole("dialog", { name: "Racksail" });
    const nav = within(sheet).getByRole("navigation", { name: "Main" });
    expect(within(nav).getByRole("button", { name: "Storage and files" })).toBeInTheDocument();
    expect(lit(nav)).toEqual(["Pools"]);
    // Its entries are tall enough for fingers.
    expect(within(nav).getByRole("link", { name: "Pools" })).toHaveClass("min-h-control-lg");
    // Unfolding a row there leaves the menu open.
    await user.click(within(nav).getByRole("button", { name: "Pages of Databases" }));
    await user.click(within(nav).getByRole("link", { name: "Database users" }));
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Racksail" })).not.toBeInTheDocument(),
    );
  });
});
