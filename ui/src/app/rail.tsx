import { Link } from "@tanstack/react-router";
import { Building2, House, type LucideIcon, ScrollText, Settings, Users } from "lucide-react";
import { lazy, Suspense, useEffect, useId, useRef, useState } from "react";
import { useIntl } from "react-intl";
import { cn } from "@/lib/utils";
import { useAddonEntries } from "./addons";
import { messages } from "./messages";
import { type NavGroup, navGroups, useActiveModules, usePermission } from "./modules";

// Add-ons' entries, and the icons they name, load apart from the shell.
const AddonNavLinks = lazy(() => import("./addon-nav"));

/** One entry of the navigation. */
export function RailLink({
  to,
  icon: Icon,
  label,
  exact,
  onNavigate,
  wide,
}: {
  to: string;
  icon: LucideIcon;
  label: string;
  exact?: boolean;
  onNavigate?: () => void;
  wide?: boolean;
}) {
  return (
    <Link
      to={to}
      activeOptions={{ exact: exact ?? false }}
      onClick={onNavigate}
      className={cn(
        "flex min-w-0 items-center rounded-md text-muted-foreground text-xs hover:bg-accent hover:text-accent-foreground focus-visible:focus-ring-inset data-[status=active]:bg-primary-subtle data-[status=active]:font-medium data-[status=active]:text-foreground",
        wide
          ? "min-h-control-lg gap-3 px-3 py-1 text-sm"
          : "flex-col gap-1 px-0.5 py-2 text-center",
      )}
    >
      <Icon className="size-5 shrink-0" aria-hidden="true" />
      {/* Labels wrap between their words, which the rail is wide enough
          for; only a word longer than the rail is wide, as a translation's
          may be, breaks, rather than being cut off or widening the rail.
          Hyphenating would break words that fit on a line of their own. */}
      <span className={cn("min-w-0 break-words", !wide && "w-full")}>{label}</span>
    </Link>
  );
}

/**
 * A module's entries. Several are a list of their own, named for the
 * module and set apart by rules, so each reads as part of its module: in
 * the rail the name is for screen readers, on the phone's menu it shows.
 */
function ModuleNavGroup({
  group,
  wide,
  onNavigate,
}: {
  group: NavGroup;
  wide?: boolean;
  onNavigate?: () => void;
}) {
  const intl = useIntl();
  const id = useId();
  const links = group.entries.map((entry) => (
    <li key={entry.id}>
      <RailLink
        to={entry.href}
        icon={entry.icon}
        label={intl.formatMessage(entry.label)}
        onNavigate={onNavigate}
        wide={wide}
      />
    </li>
  ));
  if (links.length === 1) {
    return links;
  }
  return (
    <li className="border-border border-y py-1 [&+li]:border-t-0">
      <span
        id={id}
        className={
          wide ? "block px-3 pt-1 pb-0.5 font-medium text-muted-foreground text-xs" : "sr-only"
        }
      >
        {intl.formatMessage(group.module.name)}
      </span>
      <ul aria-labelledby={id} className="flex flex-col gap-1">
        {links}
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
    changed.observe(list, { childList: true, subtree: true });
    return () => {
      list.removeEventListener("scroll", update);
      resized?.disconnect();
      changed.disconnect();
    };
  }, []);
  return [ref, more] as const;
}

/** The panel's own screens in the navigation, with what they need. */
const panelEntries = [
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
 * The navigation: Home, every module's entries the person may see, each
 * module's together and in the panel's order, the accounts, users and
 * audit log, the entries of the add-ons they may use, and Settings. It is
 * the icon rail on wide screens and the menu sheet on phones, where wide
 * lays the entries out in rows.
 */
export function NavLinks({ wide, onNavigate }: { wide?: boolean; onNavigate?: () => void }) {
  const intl = useIntl();
  const modules = useActiveModules();
  const allowed = usePermission();
  const addonNav = useAddonEntries("ui.nav");
  const panel = panelEntries.filter((entry) => allowed(entry.permission));
  const [list, more] = useScrollEdges<HTMLUListElement>();
  return (
    <div className="flex min-h-0 flex-1 flex-col gap-1">
      {/* It scrolls up and down only, by wheel, touch or keyboard, and
          draws no scroll bar, which would crowd the labels: its edges fade
          where there is more. Nothing may make it scroll sideways. */}
      <ul
        ref={list}
        data-more={more}
        className="scroll-fade relative flex min-h-0 flex-1 flex-col gap-1 overflow-y-auto overflow-x-hidden"
      >
        <li>
          <RailLink
            to="/"
            exact
            icon={House}
            label={intl.formatMessage(messages.navHome)}
            onNavigate={onNavigate}
            wide={wide}
          />
        </li>
        {navGroups(modules, intl, allowed).map((group) => (
          <ModuleNavGroup key={group.module.id} group={group} wide={wide} onNavigate={onNavigate} />
        ))}
        {panel.map((entry, i) => (
          <li key={entry.to} className={cn(i === 0 && "mt-1 border-border border-t pt-1")}>
            <RailLink
              to={entry.to}
              icon={entry.icon}
              label={intl.formatMessage(entry.label)}
              onNavigate={onNavigate}
              wide={wide}
            />
          </li>
        ))}
        {addonNav.length > 0 ? (
          <Suspense fallback={null}>
            <AddonNavLinks entries={addonNav} onNavigate={onNavigate} wide={wide} />
          </Suspense>
        ) : null}
      </ul>
      <div className="border-border border-t pt-1">
        <RailLink
          to="/settings"
          icon={Settings}
          label={intl.formatMessage(messages.navSettings)}
          onNavigate={onNavigate}
          wide={wide}
        />
      </div>
    </div>
  );
}

/**
 * How wide the rail is: wide enough for the words of the bundled modules'
 * labels in their active weight, such as "Performance", so none breaks.
 */
export const railWidth = "w-26";

/** The icon rail on the start side of every screen, from md width up. */
export function Rail() {
  const intl = useIntl();
  return (
    <nav
      id="navigation"
      tabIndex={-1}
      aria-label={intl.formatMessage(messages.navLabel)}
      className={cn(
        "hidden flex-col border-border border-e bg-card px-1 py-2 outline-none md:flex",
        railWidth,
      )}
    >
      <NavLinks />
    </nav>
  );
}
