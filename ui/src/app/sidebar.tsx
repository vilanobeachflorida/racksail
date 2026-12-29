import { Link, useRouterState } from "@tanstack/react-router";
import {
  Building2,
  ChevronRight,
  House,
  type LucideIcon,
  ScrollText,
  Settings,
  Users,
} from "lucide-react";
import {
  lazy,
  type ReactNode,
  Suspense,
  useCallback,
  useEffect,
  useId,
  useRef,
  useState,
} from "react";
import { useIntl } from "react-intl";
import { safeStorage } from "@/design/theme/prefs";
import { cn } from "@/lib/utils";
import { addonScreenPath, useAddonEntries } from "./addons";
import { messages } from "./messages";
import { useActiveModules, usePermission } from "./modules";
import { closest, type NavRow, navSections } from "./nav";
import { useShell } from "./shell-state";

// Add-ons' entries, and the icons they name, load apart from the shell.
const AddonNavLinks = lazy(() => import("./addon-nav"));

/** The address of the entry that the page is at or under, for the entries to light up. */
function useCurrent(hrefs: Iterable<string>): string | undefined {
  const path = useRouterState({ select: (s) => s.location.pathname });
  return closest(hrefs, path);
}

/** A link of the navigation, which the sidebar and the phone's menu lay out alike. */
export function NavLink({
  to,
  icon: Icon,
  label,
  lit,
  open,
  big,
  className,
  onNavigate,
}: {
  to: string;
  icon?: LucideIcon | undefined;
  label: string;
  /** Whether the page is at its address, or under it and no other entry's. */
  lit: boolean;
  /** Whether the page is one of those the entry unfolds to. */
  open?: boolean;
  /** Tall enough for fingers, as in the phone's menu. */
  big?: boolean | undefined;
  className?: string;
  onNavigate?: (() => void) | undefined;
}) {
  return (
    <Link
      to={to}
      activeOptions={{ exact: true, includeSearch: false }}
      // The router says so itself of a link to the very page.
      {...(lit ? { "aria-current": "true" as const, "data-lit": "" } : {})}
      onClick={onNavigate}
      className={cn(
        "flex min-w-0 flex-1 items-center gap-3 rounded-md px-3 py-1 text-sm hover:bg-accent hover:text-accent-foreground focus-visible:focus-ring-inset",
        big ? "min-h-control-lg" : "min-h-control-sm",
        // A row stands out more than the pages it unfolds to.
        lit
          ? "bg-primary-subtle font-medium text-foreground"
          : cn(Icon ? "text-foreground" : "text-muted-foreground", open && "font-medium"),
        className,
      )}
    >
      {Icon ? (
        <Icon
          className={cn("size-4 shrink-0", !lit && !open && "text-muted-foreground")}
          aria-hidden="true"
        />
      ) : null}
      <span className="min-w-0 break-words">{label}</span>
    </Link>
  );
}

/** What someone folded and unfolded, which their browser keeps. */
interface Folds {
  /** The headings whose rows are folded away. */
  sections: readonly string[];
  /** The rows that stay unfolded wherever the person is. */
  rows: readonly string[];
}

const foldsKey = "racksail.shell.nav";

function loadFolds(): Folds {
  const names = (value: unknown) =>
    Array.isArray(value) ? value.filter((v): v is string => typeof v === "string") : [];
  try {
    const raw = JSON.parse(safeStorage()?.getItem(foldsKey) ?? "{}") as Partial<Folds>;
    return { sections: names(raw.sections), rows: names(raw.rows) };
  } catch {
    return { sections: [], rows: [] };
  }
}

function useFolds() {
  const [folds, setFolds] = useState(loadFolds);
  const toggle = useCallback((list: keyof Folds, id: string, on: boolean) => {
    setFolds((was) => {
      const others = was[list].filter((other) => other !== id);
      const next = { ...was, [list]: on ? [...others, id] : others };
      try {
        safeStorage()?.setItem(foldsKey, JSON.stringify(next));
      } catch {
        // They stay for this visit.
      }
      return next;
    });
  }, []);
  return [folds, toggle] as const;
}

/**
 * A row and, beneath it, its pages: while the person is on one of them, or
 * once they unfold it. A row with a single page is only a link.
 */
function Row({
  row,
  current,
  kept,
  onKeep,
  big,
  onNavigate,
}: {
  row: NavRow;
  current: string | undefined;
  /** Whether the row stays unfolded when the person is elsewhere. */
  kept: boolean;
  onKeep: (kept: boolean) => void;
  big?: boolean | undefined;
  onNavigate?: (() => void) | undefined;
}) {
  const intl = useIntl();
  const id = useId();
  const page = row.pages.find((p) => p.href === current);
  const here = page !== undefined || row.href === current;
  // Someone who folds the row they are in finds it folded until they come
  // back to it from elsewhere.
  const [shut, setShut] = useState(false);
  if (shut && !here) {
    setShut(false);
  }
  const open = row.pages.length > 0 && (here ? !shut : kept);
  const label = intl.formatMessage(row.label);
  return (
    <li>
      <div className="relative flex">
        <NavLink
          to={row.href}
          icon={row.icon}
          label={label}
          lit={here && !(page && open)}
          open={here}
          big={big}
          className={cn(row.pages.length > 0 && (big ? "pe-12" : "pe-9"))}
          onNavigate={onNavigate}
        />
        {row.pages.length > 0 ? (
          <button
            type="button"
            aria-expanded={open}
            aria-controls={id}
            aria-label={intl.formatMessage(messages.navPages, { name: label })}
            onClick={() => {
              if (here) {
                setShut(open);
              }
              if (!here || open) {
                onKeep(!open);
              }
            }}
            className={cn(
              "absolute inset-y-0 end-1 my-auto flex items-center justify-center rounded-sm text-muted-foreground hover:text-foreground focus-visible:focus-ring-inset",
              big ? "size-10" : "size-6",
            )}
          >
            <ChevronRight
              className={cn("size-4 transition-transform", open ? "rotate-90" : "rtl:rotate-180")}
              aria-hidden="true"
            />
          </button>
        ) : null}
      </div>
      {row.pages.length > 0 ? (
        <ul
          id={id}
          aria-label={label}
          hidden={!open}
          className="ms-5 mt-px flex flex-col gap-px border-border border-s ps-2"
        >
          {row.pages.map((p) => (
            <li key={p.href} className="flex">
              <NavLink
                to={p.href}
                label={intl.formatMessage(p.label)}
                lit={p.href === current}
                big={big}
                onNavigate={onNavigate}
              />
            </li>
          ))}
        </ul>
      ) : null}
    </li>
  );
}

/** A heading with its rows, which it folds away when pressed. */
function Section({
  name,
  here,
  folded,
  onFold,
  children,
}: {
  name: string;
  /** Whether the page is one of its rows', which it shows while they are folded away. */
  here: boolean;
  folded: boolean;
  onFold: (folded: boolean) => void;
  children: ReactNode;
}) {
  const id = useId();
  return (
    <li className="mt-3">
      <button
        type="button"
        id={`${id}-name`}
        aria-expanded={!folded}
        aria-controls={id}
        onClick={() => onFold(!folded)}
        className={cn(
          "flex min-h-6 w-full items-center gap-1 rounded-sm px-3 text-start font-medium text-xs hover:text-foreground focus-visible:focus-ring-inset",
          folded && here ? "text-foreground" : "text-muted-foreground",
        )}
      >
        <span className="min-w-0 break-words">{name}</span>
        <ChevronRight
          className={cn("size-3 transition-transform", folded ? "rtl:rotate-180" : "rotate-90")}
          aria-hidden="true"
        />
      </button>
      <ul
        id={id}
        aria-labelledby={`${id}-name`}
        hidden={folded}
        className="mt-1 flex flex-col gap-px"
      >
        {children}
      </ul>
    </li>
  );
}

/**
 * Which edges of a list that scrolls up and down have more beyond them, as
 * its data-more attribute says for the scroll-fade utility: "above",
 * "below", "both", or nothing when all of it shows. It follows the list as
 * it scrolls, as it is resized and as entries come and go.
 */
function useScrollEdges<T extends HTMLElement>() {
  const ref = useRef<T>(null);
  const [more, setMore] = useState<"above" | "below" | "both" | undefined>();
  useEffect(() => {
    const list = ref.current;
    if (!list) {
      return;
    }
    const update = () => {
      const above = list.scrollTop > 1;
      const below = list.scrollTop + list.clientHeight < list.scrollHeight - 1;
      setMore(above && below ? "both" : above ? "above" : below ? "below" : undefined);
    };
    update();
    list.addEventListener("scroll", update, { passive: true });
    const resized = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(update);
    resized?.observe(list);
    const changed = new MutationObserver(update);
    changed.observe(list, { childList: true, subtree: true, attributeFilter: ["hidden"] });
    return () => {
      list.removeEventListener("scroll", update);
      resized?.disconnect();
      changed.disconnect();
    };
  }, []);
  return [ref, more] as const;
}

const rowAddresses = (row: NavRow) => [row.href, ...row.pages.map((page) => page.href)];

/** The panel's own screens in the navigation, with what they need. */
const people = [
  {
    to: "/accounts",
    icon: Building2,
    label: messages.navAccounts,
    permission: "core.account.read",
  },
  { to: "/users", icon: Users, label: messages.navUsers, permission: "core.user.read" },
  { to: "/audit", icon: ScrollText, label: messages.navAudit, permission: "core.audit.read" },
];

/**
 * The navigation: Home, then what the person may see of each module under
 * the headings of nav.ts, the accounts, users and audit log, the entries of
 * the add-ons they may use, and Settings, which stays in place while the
 * rest scrolls. It is the sidebar on wide screens and the menu on phones,
 * where big makes the entries tall enough for fingers.
 */
export function NavLinks({ big, onNavigate }: { big?: boolean; onNavigate?: () => void }) {
  const intl = useIntl();
  const modules = useActiveModules();
  const allowed = usePermission();
  const addonNav = useAddonEntries("ui.nav");
  const addonPages = addonNav.map(addonScreenPath);
  const sections = navSections(modules, intl, allowed);
  const own = people.filter((entry) => allowed(entry.permission));
  const current = useCurrent([
    "/",
    ...sections.flatMap((s) => s.rows.flatMap(rowAddresses)),
    ...own.map((entry) => entry.to),
    ...addonPages,
    "/settings",
  ]);
  const [folds, fold] = useFolds();
  const [list, more] = useScrollEdges<HTMLUListElement>();
  // Where someone is shows as they get there, however long the list is.
  // biome-ignore lint/correctness/useExhaustiveDependencies: the list is read once the entry is lit
  useEffect(() => {
    list.current?.querySelector("[data-lit]")?.scrollIntoView?.({ block: "nearest" });
  }, [current, list]);
  const section = (id: string, name: string, hrefs: readonly string[], rows: ReactNode) => (
    <Section
      key={id}
      name={name}
      here={current !== undefined && hrefs.includes(current)}
      folded={folds.sections.includes(id)}
      onFold={(folded) => fold("sections", id, folded)}
    >
      {rows}
    </Section>
  );
  return (
    <div className="flex min-h-0 flex-1 flex-col gap-2">
      {/* It scrolls up and down only, by wheel, touch or keyboard, and
          draws no scroll bar, which would crowd the entries: its edges fade
          where there is more. Nothing may make it scroll sideways. */}
      <ul
        ref={list}
        data-more={more}
        className="scroll-fade relative flex min-h-0 flex-1 flex-col overflow-y-auto overflow-x-hidden"
      >
        <li className="flex">
          <NavLink
            to="/"
            icon={House}
            label={intl.formatMessage(messages.navHome)}
            lit={current === "/"}
            big={big}
            onNavigate={onNavigate}
          />
        </li>
        {sections.map((s) =>
          section(
            s.id,
            intl.formatMessage(s.label),
            s.rows.flatMap(rowAddresses),
            s.rows.map((row) => (
              <Row
                key={row.id}
                row={row}
                current={current}
                kept={folds.rows.includes(row.id)}
                onKeep={(kept) => fold("rows", row.id, kept)}
                big={big}
                onNavigate={onNavigate}
              />
            )),
          ),
        )}
        {own.length > 0
          ? section(
              "people",
              intl.formatMessage(messages.navPeople),
              own.map((entry) => entry.to),
              own.map((entry) => (
                <li key={entry.to} className="flex">
                  <NavLink
                    to={entry.to}
                    icon={entry.icon}
                    label={intl.formatMessage(entry.label)}
                    lit={current === entry.to}
                    big={big}
                    onNavigate={onNavigate}
                  />
                </li>
              )),
            )
          : null}
        {addonNav.length > 0
          ? section(
              "addons",
              intl.formatMessage(messages.navAddons),
              addonPages,
              <Suspense fallback={null}>
                <AddonNavLinks
                  entries={addonNav}
                  current={current}
                  big={big}
                  onNavigate={onNavigate}
                />
              </Suspense>,
            )
          : null}
      </ul>
      <div className="flex border-border border-t pt-2">
        <NavLink
          to="/settings"
          icon={Settings}
          label={intl.formatMessage(messages.navSettings)}
          lit={current === "/settings"}
          big={big}
          onNavigate={onNavigate}
        />
      </div>
    </div>
  );
}

/** Windows at least this wide show the sidebar; narrower ones open it over the page. */
export const sidebarQuery = "(min-width: 64rem)";

/** How wide the sidebar is, and the frame that keeps its place while the panel loads. */
export const sidebarWidth = "w-56";

/** The navigation on the start side of every screen, unless someone hides it. */
export function Sidebar() {
  const intl = useIntl();
  const shell = useShell();
  if (shell.navHidden) {
    return null;
  }
  return (
    <nav
      id="navigation"
      tabIndex={-1}
      aria-label={intl.formatMessage(messages.navLabel)}
      className={cn(
        "hidden shrink-0 flex-col border-border border-e bg-card p-2 outline-none lg:flex",
        sidebarWidth,
      )}
    >
      <NavLinks />
    </nav>
  );
}
