import { Briefcase, type LucideIcon } from "lucide-react";
import type { IntlShape, MessageDescriptor } from "react-intl";
import type { ModuleId } from "@/modules/registry";
import { messages } from "./messages";
import { navGroups, type ResolvedNavEntry, type ShellModules } from "./modules";

/** A page of a module's, named by the module's id and the entry's. */
type PageName = `${ModuleId}.${string}`;

/**
 * A row of the sidebar: a module with its pages, or a page by itself. A
 * module can also list pages of other modules, where people look for them,
 * while it's on. One without a page for the whole module has its icon here.
 */
type Row =
  | ModuleId
  | PageName
  | { readonly module: ModuleId; readonly icon?: LucideIcon; readonly also?: readonly PageName[] };

/**
 * The sidebar's headings, with the rows under each: by what people come
 * for, whichever module it is from. Every bundled module has its row under
 * one of them, which nav.test.ts checks.
 */
export const layout: readonly {
  readonly id: string;
  readonly label: MessageDescriptor;
  readonly rows: readonly Row[];
}[] = [
  {
    id: "storage",
    label: messages.navStorage,
    rows: ["storage", "shares", "files", "backups"],
  },
  {
    id: "apps",
    label: messages.navApps,
    rows: [{ module: "marketplace", also: ["home.apps"] }, "containers", "vms"],
  },
  {
    id: "hosting",
    label: messages.navHosting,
    rows: ["web", "databases", "dns", "mail", "builder", { module: "hosting", icon: Briefcase }],
  },
  {
    id: "system",
    label: messages.navSystem,
    rows: [
      { module: "monitoring", also: ["home.sensors", "home.ups"] },
      { module: "network", also: ["home.vpns", "home.mesh", "home.dns", "home.wake"] },
      "files.terminal",
      "performance",
      "security",
      "automations",
      "ai",
      "cluster",
      "migration",
      "home",
    ],
  },
];

export interface NavRow {
  /** The module's id, or the page's name for a page by itself. */
  readonly id: string;
  readonly label: MessageDescriptor;
  readonly icon: LucideIcon;
  readonly href: string;
  /** What the row unfolds to; none when it is the only page. */
  readonly pages: readonly ResolvedNavEntry[];
}

export interface NavSection {
  readonly id: string;
  readonly label: MessageDescriptor;
  /** At least one. */
  readonly rows: readonly NavRow[];
}

const pageName = (entry: ResolvedNavEntry) => `${entry.module.id}.${entry.id}`;

/**
 * The sidebar's headings with the rows the person may see, leaving out the
 * headings without any. A row is named for the module's first page and
 * unfolds to the others; one without a first page, or whose first page the
 * person may not see, is named for the module and lists every page.
 */
export function navSections(
  modules: ShellModules,
  intl: IntlShape,
  allowed: (permission: string | undefined) => boolean = () => true,
): NavSection[] {
  const groups = new Map(navGroups(modules, intl, allowed).map((g) => [g.module.id, g] as const));
  const pages = new Map(
    [...groups.values()].flatMap((g) => g.entries.map((e) => [pageName(e), e] as const)),
  );
  // The pages that are listed elsewhere than with their module.
  const moved = new Set<string>();
  for (const { rows } of layout) {
    for (const row of rows) {
      if (typeof row !== "string") {
        for (const page of groups.has(row.module) ? (row.also ?? []) : []) {
          moved.add(page);
        }
      } else if (row.includes(".")) {
        moved.add(row);
      }
    }
  }
  const resolve = (row: Row): NavRow | null => {
    const page = typeof row === "string" ? pages.get(row) : undefined;
    if (page) {
      return { id: pageName(page), label: page.label, icon: page.icon, href: page.href, pages: [] };
    }
    const { module, icon, also = [] } = typeof row === "string" ? { module: row as ModuleId } : row;
    const group = groups.get(module);
    const own = group?.entries.filter((e) => !moved.has(pageName(e))) ?? [];
    const all = [...own, ...also.flatMap((name) => pages.get(name) ?? [])];
    const [start] = all;
    if (!group || !start) {
      return null;
    }
    // Which its first page is, unless it has none or the person may not see
    // it, or the only one they may.
    const first = start.href === `/${module}` || all.length === 1 ? start : undefined;
    return {
      id: module,
      label: first?.label ?? group.module.name,
      icon: icon ?? start.icon,
      href: start.href,
      pages: all.filter((e) => e !== first),
    };
  };
  return layout.flatMap(({ id, label, rows }) => {
    const shown = rows.flatMap((row) => resolve(row) ?? []);
    return shown.length > 0 ? [{ id, label, rows: shown }] : [];
  });
}

/** The address among those given that a page is at or closest under. */
export function closest(hrefs: Iterable<string>, path: string): string | undefined {
  let found: string | undefined;
  for (const href of hrefs) {
    const under = href === "/" ? path === "/" : path === href || path.startsWith(`${href}/`);
    if (under && href.length > (found?.length ?? 0)) {
      found = href;
    }
  }
  return found;
}
