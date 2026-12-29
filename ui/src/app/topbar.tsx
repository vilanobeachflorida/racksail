import { Link, useMatches } from "@tanstack/react-router";
import {
  ChevronRight,
  CircleHelp,
  ListChecks,
  Menu,
  Monitor,
  Moon,
  PanelRight,
  Search,
  Sun,
} from "lucide-react";
import { useRef } from "react";
import { useIntl } from "react-intl";
import { Badge } from "@/design/components/ui/badge";
import { Button } from "@/design/components/ui/button";
import { DeferredMenu } from "@/design/components/ui/deferred-menu";
import { Tooltip } from "@/design/components/ui/tooltip";
import type { Preferences } from "@/design/theme/prefs";
import { useTheme } from "@/design/theme/provider";
import { useMediaQuery } from "@/lib/media";
import { cn } from "@/lib/utils";
import { BrandLogo, useBrandName } from "./brand";
import { UserMenu } from "./identity/user-menu";
import { messages } from "./messages";
import { useModules } from "./modules";
import { routeTitle, usePageTitles } from "./page-title";
import { PowerMenu } from "./power/menu";
import { useShell } from "./shell-state";
import { ariaKeyShortcuts, ShortcutKeys } from "./shortcuts";
import { sidebarQuery } from "./sidebar";

/** The documentation site; the panel links to it but never loads anything from it. */
export const docsURL = "https://vilanobeachflorida.github.io/racksail/";

/** A route's address without the slash a module's first page has at its end. */
function bare(pathname: string): string {
  return pathname.replace(/\/$/, "");
}

/**
 * Where the page is: Home, then each route above it that names itself,
 * with a message or, for pages such as a resource's, through its screen. A
 * module's first page often has the module's name, which is there once.
 */
export function Breadcrumbs() {
  const intl = useIntl();
  const matches = useMatches();
  const titles = usePageTitles();
  const modules = useModules();
  const trail = matches
    .map((match) => {
      const title = routeTitle(match, modules);
      return {
        match,
        title: titles[match.id]?.crumb ?? (title ? intl.formatMessage(title) : ""),
      };
    })
    .filter(({ match, title }) => title !== "" && match.pathname !== "/")
    .filter(
      ({ match, title }, i, all) =>
        all.findIndex(
          (m) =>
            m.match.pathname === match.pathname ||
            (m.title === title && bare(m.match.pathname) === bare(match.pathname)),
        ) === i,
    );
  return (
    // Phones have no room beside the top bar's buttons, so the page's name
    // takes a row of its own under them, as wide as the bar; wider screens
    // have it between the logo and the buttons.
    <nav
      aria-label={intl.formatMessage(messages.breadcrumb)}
      className={cn(
        "order-last min-w-0 basis-full sm:order-none sm:flex-1 sm:basis-auto",
        trail.length === 0 && "hidden sm:block",
      )}
    >
      <ol className="flex min-w-0 items-center gap-1 text-sm">
        <li className="hidden shrink-0 sm:block">
          <Link
            to="/"
            className="rounded-sm text-muted-foreground hover:text-foreground focus-visible:focus-ring"
          >
            {intl.formatMessage(messages.navHome)}
          </Link>
        </li>
        {trail.map(({ match, title }, i) => {
          const last = i === trail.length - 1;
          return (
            // Phones only have room for the page itself.
            <li
              key={match.id}
              className={cn("min-w-0 items-center gap-1", last ? "flex" : "hidden sm:flex")}
            >
              <ChevronRight
                className="hidden size-4 shrink-0 text-muted-foreground sm:block rtl:rotate-180"
                aria-hidden="true"
              />
              {last ? (
                <span aria-current="page" className="truncate font-medium">
                  {title}
                </span>
              ) : (
                <Link
                  to={match.pathname}
                  className="truncate rounded-sm text-muted-foreground hover:text-foreground focus-visible:focus-ring"
                >
                  {title}
                </Link>
              )}
            </li>
          );
        })}
      </ol>
    </nav>
  );
}

function AppearanceMenu() {
  const intl = useIntl();
  const { preferences, setPreferences, mode } = useTheme();
  const Icon = preferences.mode === "system" ? Monitor : mode === "dark" ? Moon : Sun;
  return (
    <DeferredMenu
      tooltip={intl.formatMessage(messages.appearanceMenu)}
      trigger={
        <Button
          variant="ghost"
          size="icon"
          aria-label={intl.formatMessage(messages.appearanceMenu)}
        >
          <Icon aria-hidden="true" />
        </Button>
      }
      align="end"
      entries={[
        { kind: "label", key: "mode", content: intl.formatMessage(messages.appearanceMode) },
        {
          kind: "radio",
          key: "modes",
          value: preferences.mode,
          onValueChange: (v) => setPreferences({ mode: v as Preferences["mode"] }),
          options: [
            { value: "system", content: intl.formatMessage(messages.modeSystem) },
            { value: "light", content: intl.formatMessage(messages.modeLight) },
            { value: "dark", content: intl.formatMessage(messages.modeDark) },
          ],
        },
        { kind: "separator", key: "more-above" },
        {
          kind: "item",
          key: "more",
          link: true,
          content: (
            <Link to="/settings/appearance">{intl.formatMessage(messages.appearanceMore)}</Link>
          ),
        },
      ]}
    />
  );
}

/**
 * Help: the keyboard shortcuts, the documentation's search, which shares
 * the assistant's, and the documentation.
 */
function HelpMenu() {
  const intl = useIntl();
  const shell = useShell();
  // What focus goes back to once the documentation's search closes.
  const button = useRef<HTMLButtonElement>(null);
  return (
    <DeferredMenu
      tooltip={intl.formatMessage(messages.help)}
      trigger={
        <Button
          ref={button}
          variant="ghost"
          size="icon"
          aria-label={intl.formatMessage(messages.help)}
        >
          <CircleHelp aria-hidden="true" />
        </Button>
      }
      align="end"
      entries={[
        {
          kind: "item",
          key: "shortcuts",
          content: intl.formatMessage(messages.shortcutsTitle),
          onSelect: () => shell.setShortcutsOpen(true),
        },
        {
          kind: "item",
          key: "search",
          content: intl.formatMessage(messages.helpSearch),
          opensDialog: true,
          onSelect: () => shell.searchDocs("", button.current),
        },
        {
          kind: "item",
          key: "docs",
          link: true,
          content: (
            <a href={docsURL} target="_blank" rel="noreferrer">
              {intl.formatMessage(messages.helpDocs)}
            </a>
          ),
        },
      ]}
    />
  );
}

/**
 * Shows the navigation: over the page in narrow windows, and in wide ones
 * beside it, which the button also hides to give the page the room.
 */
function MenuButton() {
  const intl = useIntl();
  const shell = useShell();
  const beside = useMediaQuery(sidebarQuery);
  const label = intl.formatMessage(
    beside ? (shell.navHidden ? messages.navShow : messages.navHide) : messages.navOpen,
  );
  return (
    <Tooltip content={label}>
      <Button
        id="menu-button"
        variant="ghost"
        size="icon"
        aria-label={label}
        aria-expanded={beside ? !shell.navHidden : shell.navOpen}
        onClick={() => (beside ? shell.setNavHidden(!shell.navHidden) : shell.setNavOpen(true))}
      >
        <Menu aria-hidden="true" />
      </Button>
    </Tooltip>
  );
}

/**
 * The bar above every screen: the button for the navigation, where the page
 * is, the command bar, jobs, the assistant, the appearance settings, help,
 * the server's power button and the person's own menu.
 */
export function TopBar({ runningJobs }: { runningJobs: number }) {
  const intl = useIntl();
  const shell = useShell();
  const brandName = useBrandName();
  return (
    // On phones the bar wraps: the page's name has a row of its own, and on
    // the narrowest screens the buttons that don't fit go to the end of the
    // next row, under the others.
    <header className="flex shrink-0 flex-wrap items-center justify-end gap-x-1 gap-y-1 border-border border-b bg-card px-3 py-2.5 sm:h-14 sm:flex-nowrap sm:gap-x-2 sm:px-4 sm:py-0">
      <MenuButton />
      <Link
        to="/"
        className="flex shrink-0 items-center gap-2 rounded-md font-semibold text-lg focus-visible:focus-ring"
        aria-label={brandName}
      >
        <BrandLogo />
      </Link>
      <div className="mx-2 hidden h-6 w-px bg-border sm:block" aria-hidden="true" />
      <Breadcrumbs />
      <Button
        variant="outline"
        className="hidden w-64 justify-between gap-3 text-muted-foreground md:inline-flex lg:w-72"
        onClick={() => shell.setCommandOpen(true)}
        aria-keyshortcuts={ariaKeyShortcuts("mod+k")}
      >
        <span className="flex min-w-0 items-center gap-2">
          <Search aria-hidden="true" />
          <span className="truncate">{intl.formatMessage(messages.commandOpen)}</span>
        </span>
        {/* The button names its shortcut with aria-keyshortcuts. */}
        <span aria-hidden="true" className="shrink-0">
          <ShortcutKeys keys="mod+k" />
        </span>
      </Button>
      <Button
        variant="ghost"
        size="icon"
        className="ms-auto sm:ms-0 md:hidden"
        aria-label={intl.formatMessage(messages.commandOpen)}
        onClick={() => shell.setCommandOpen(true)}
      >
        <Search aria-hidden="true" />
      </Button>
      <Tooltip content={intl.formatMessage(messages.jobsOpen)}>
        <Button
          variant="ghost"
          size="icon"
          className="relative"
          aria-label={
            runningJobs > 0
              ? intl.formatMessage(messages.jobsOpenRunning, { count: runningJobs })
              : intl.formatMessage(messages.jobsOpen)
          }
          onClick={() => shell.setJobsOpen(true)}
        >
          <ListChecks aria-hidden="true" />
          {runningJobs > 0 ? (
            <Badge
              variant="accent"
              className="absolute -end-1.5 -top-1.5 h-5 min-w-5 justify-center px-1 leading-none"
            >
              {intl.formatNumber(runningJobs)}
            </Badge>
          ) : null}
        </Button>
      </Tooltip>
      {shell.assistant ? (
        <Tooltip
          content={intl.formatMessage(
            shell.assistantOpen ? messages.assistantClose : messages.assistantOpen,
          )}
        >
          <Button
            variant="ghost"
            size="icon"
            aria-label={intl.formatMessage(
              shell.assistantOpen ? messages.assistantClose : messages.assistantOpen,
            )}
            aria-pressed={shell.assistantOpen}
            onClick={() => shell.setAssistantOpen(!shell.assistantOpen)}
          >
            <PanelRight className="rtl:-scale-x-100" aria-hidden="true" />
          </Button>
        </Tooltip>
      ) : null}
      <AppearanceMenu />
      <HelpMenu />
      <PowerMenu />
      <UserMenu />
    </header>
  );
}
