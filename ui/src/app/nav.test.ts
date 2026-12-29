import { Box } from "lucide-react";
import { createIntl } from "react-intl";
import { describe, expect, it } from "vitest";
import { loadMessages } from "@/lib/i18n";
import { loadModules, type ModuleId, moduleIds } from "@/modules/registry";
import type { ShellModule } from "@/modules/types";
import { closest, layout, type NavRow, navSections } from "./nav";

const modules = await loadModules();
const messages = await loadMessages("en", moduleIds);
const intl = createIntl({ locale: "en", messages });

const say = (label: { id?: string }) => messages[label.id ?? ""] as string;
const entryNames = modules.flatMap((m) => (m.nav ?? []).map((e) => `${m.id}.${e.id}`));
const some = (...ids: ModuleId[]) => modules.filter((m) => ids.includes(m.id));

/** The sidebar as text: each heading's rows, and the pages each unfolds to. */
const outline = (...args: Parameters<typeof navSections>) =>
  Object.fromEntries(
    navSections(...args).map((s) => [
      say(s.label),
      s.rows.map((r) =>
        r.pages.length > 0 ? [say(r.label), ...r.pages.map((p) => say(p.label))] : say(r.label),
      ),
    ]),
  );

describe("the sidebar's layout", () => {
  const rows = layout.flatMap((section) => section.rows);
  const placed = rows.flatMap((row) =>
    typeof row === "string" ? [row] : [row.module, ...(row.also ?? [])],
  );

  it("has a row for every bundled module and names only what there is", () => {
    const known = new Set<string>([...moduleIds, ...entryNames]);
    expect(placed.filter((name) => !known.has(name))).toEqual([]);
    expect(placed.filter((name, i) => placed.indexOf(name) !== i)).toEqual([]);
    expect(moduleIds.filter((id) => !placed.includes(id))).toEqual([]);
  });

  it("lists every page of every module once", () => {
    const hrefs = (row: NavRow) => [...new Set([row.href, ...row.pages.map((p) => p.href)])];
    const listed = navSections(modules, intl).flatMap((s) => s.rows.flatMap(hrefs));
    const all = modules.flatMap((m) =>
      (m.nav ?? []).map((e) => (e.to === "/" ? `/${m.id}` : `/${m.id}${e.to}`)),
    );
    expect(listed.toSorted()).toEqual(all.toSorted());
  });

  it("keeps a home server's list short enough to read at a glance", () => {
    const sections = navSections(
      some(
        ...(["ai", "automations", "backups", "containers", "files", "home"] as const),
        ...(["marketplace", "monitoring", "network", "shares", "storage", "vms"] as const),
      ),
      intl,
    );
    // With Home, the people's rows and Settings, that is about a window's height.
    expect(sections.map((s) => say(s.label))).toEqual(["Storage and files", "Apps", "System"]);
    expect(sections.flatMap((s) => s.rows).length).toBeLessThanOrEqual(14);
  });
});

describe("the sidebar's rows", () => {
  it("name a module by its first page and unfold to the others", () => {
    expect(outline(some("storage", "shares", "containers"), intl)).toEqual({
      "Storage and files": [
        ["Storage", "Disks", "Pools", "Cache", "Volumes"],
        ["Shares", "Share users"],
      ],
      Apps: ["Containers"],
    });
  });

  it("list pages where people look for them while that module is on", () => {
    const extras = outline(some("home", "network", "monitoring", "marketplace"), intl);
    expect(extras.System).toEqual([
      expect.arrayContaining(["Monitoring", "Sensors", "UPS"]),
      ["Network", "VPN", "Mesh network", "Dynamic DNS", "Wake-on-LAN"],
      "Home extras",
    ]);
    expect(extras.Apps).toEqual([expect.arrayContaining(["Marketplace", "App sign-in"])]);
    // By itself, the module lists them all.
    expect(outline(some("home"), intl)).toEqual({
      System: [expect.arrayContaining(["Home extras", "UPS", "VPN", "Sensors", "App sign-in"])],
    });
  });

  it("name a module without a first page by its own name", () => {
    const [section] = navSections(some("cluster"), intl);
    const [row] = section?.rows ?? [];
    expect(say(row?.label ?? {})).toBe("Multi-server");
    expect(row?.pages[0]?.href).toBe(row?.href);
    expect(row?.pages.length).toBeGreaterThan(1);
  });

  it("leave out what the person may not see", () => {
    const pools = { id: "pools", label: { id: "storage.nav.pools" }, icon: Box, to: "/pools" };
    const disks = { id: "disks", label: { id: "storage.nav.disks" }, icon: Box, to: "/disks" };
    const start = { id: "volumes", label: { id: "storage.nav.volumes" }, icon: Box, to: "/" };
    const storage: ShellModule = {
      id: "storage",
      name: { id: "storage.name" },
      nav: [
        { ...start, order: 1, permission: "see.all" },
        { ...disks, order: 2, permission: "see.disks" },
        { ...pools, order: 3, permission: "see.pools" },
      ],
    };
    const seen = (...permissions: string[]) =>
      outline([storage], intl, (p) => permissions.includes(p ?? ""))["Storage and files"];
    expect(seen("see.all", "see.pools")).toEqual([["Volumes", "Pools"]]);
    // Without the first page, the others go under the module's name.
    expect(seen("see.disks", "see.pools")).toEqual([["Storage", "Disks", "Pools"]]);
    // One that is left is a row by itself, and none leave no heading behind.
    expect(seen("see.pools")).toEqual(["Pools"]);
    expect(seen()).toBeUndefined();
  });
});

describe("the closest address", () => {
  const hrefs = ["/", "/storage", "/storage/pools", "/web"];

  it("is the page's own or the nearest above it", () => {
    expect(closest(hrefs, "/")).toBe("/");
    expect(closest(hrefs, "/storage/pools")).toBe("/storage/pools");
    expect(closest(hrefs, "/storage/pools/pool_1/edit")).toBe("/storage/pools");
    expect(closest(hrefs, "/storage/disks")).toBe("/storage");
  });

  it("isn't Home, or one that only starts the same, for pages elsewhere", () => {
    expect(closest(hrefs, "/webhooks")).toBeUndefined();
    expect(closest(hrefs, "/nowhere")).toBeUndefined();
  });
});
