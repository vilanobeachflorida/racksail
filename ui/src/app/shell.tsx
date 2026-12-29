import { Link, Outlet, useMatches, useNavigate } from "@tanstack/react-router";
import { ListChecks } from "lucide-react";
import { lazy, type ReactNode, Suspense, useEffect, useMemo, useRef, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Skeleton } from "@/design/components/ui/skeleton";
import { Toaster } from "@/design/components/ui/toaster";
import { streams } from "@/lib/api/operations";
import { jobDone } from "@/lib/changes";
import type { TimelineEvent } from "@/lib/events";
import { useLiveEvents } from "@/lib/live";
import { useMediaQuery } from "@/lib/media";
import { cn } from "@/lib/utils";
import { AddonEntriesWatch } from "./addons";
import { AssistantDock } from "./assistant-dock";
import { BrandMark, useBrandName } from "./brand";
import { ChangeTrackerProvider } from "./changes/tracker";
import { RouteAnnouncer, useNeedsFocusToScroll, useRouteFocus } from "./focus";
import { ImpersonationBanner } from "./identity/banner";
import { useSession } from "./identity/session";
import { useJobs } from "./jobs";
import { messages } from "./messages";
import {
  moduleCommands,
  runContributed,
  useActiveModules,
  useModules,
  usePermission,
  useRestsReady,
} from "./modules";
import { ModuleOverlays } from "./overlays";
import { PageTitleProvider, routeTitle, usePageTitles } from "./page-title";
import { ScreenMessages } from "./screens/catalog";
import { useShell } from "./shell-state";
import { type Binding, useShortcuts } from "./shortcuts";
import { Sidebar, sidebarQuery, sidebarWidth } from "./sidebar";
import { TopBar } from "./topbar";

// The command bar, the jobs drawer, the shortcuts' help, the documentation's
// search and the navigation sheet of phones load the first time they open,
// which keeps them out of what the browser loads before it can show the
// panel.
const CommandBar = lazy(() => import("./command-bar"));
const Jobs = lazy(() => import("./jobs-panel"));
const ShortcutsHelp = lazy(() => import("./shortcuts-help"));
const DocsSearch = lazy(() => import("./docs-search"));
const MobileNav = lazy(() => import("./nav-sheet"));
// Only a server that runs from a USB stick and keeps nothing yet shows it.
const MemoryBanner = lazy(() => import("./stick/banner"));

/** Whether something has been open, so it stays mounted to close smoothly. */
function useOpenedOnce(open: boolean): boolean {
  const [opened, setOpened] = useState(open);
  if (open && !opened) {
    setOpened(true);
  }
  return opened || open;
}

/**
 * Keeps the browser tab's title on the deepest route that names its page,
 * with a message or, for pages such as a resource's, through its screen.
 */
function useDocumentTitle() {
  const intl = useIntl();
  const matches = useMatches();
  const titles = usePageTitles();
  const modules = useModules();
  let page = "";
  for (const match of matches.toReversed()) {
    const given = titles[match.id];
    if (given) {
      page = given.document ?? given.crumb;
      break;
    }
    const title = routeTitle(match, modules);
    if (title) {
      page = intl.formatMessage(title);
      break;
    }
  }
  const name = useBrandName();
  useEffect(() => {
    document.title = page ? intl.formatMessage(messages.documentTitle, { page, name }) : name;
  }, [intl, page, name]);
}

function SkipLinks() {
  const intl = useIntl();
  const shell = useShell();
  // Where the navigation isn't on the page, the link goes to the button
  // that shows it.
  const beside = useMediaQuery(sidebarQuery) && !shell.navHidden;
  const link =
    "sr-only focus:not-sr-only focus:absolute focus:start-2 focus:top-2 focus:z-50 focus:rounded-md focus:bg-card focus:px-3 focus:py-2 focus:shadow-md focus:focus-ring";
  return (
    <div>
      <a href="#content" className={link}>
        {intl.formatMessage(messages.skipToContent)}
      </a>
      <a href={beside ? "#navigation" : "#menu-button"} className={link}>
        {intl.formatMessage(messages.skipToNav)}
      </a>
      {shell.assistant && shell.docked && shell.assistantOpen ? (
        <a href="#assistant" className={link}>
          {intl.formatMessage(messages.skipToAssistant)}
        </a>
      ) : null}
    </div>
  );
}

/**
 * The frame around every screen: skip links, the top bar, the sidebar,
 * the content, the assistant dock and the command bar, jobs drawer and
 * shortcut help they open, what modules show in front of every screen,
 * with the titles screens give their pages and the tracker that follows
 * the changes people apply.
 */
export function Shell() {
  return (
    <PageTitleProvider>
      <ChangeTrackerProvider>
        <Frame />
      </ChangeTrackerProvider>
    </PageTitleProvider>
  );
}

/**
 * Shows what offers everything modules add, such as the command bar, once
 * the rests of the modules that are on have loaded, which they usually
 * have by the time it opens.
 */
function WithRests({ children }: { children: ReactNode }) {
  return useRestsReady(useActiveModules()) ? children : null;
}

/**
 * Reads the session again when a module is turned on, off or removed, by
 * anyone and from anywhere, a profile included: the session says which
 * modules are on, and with them what the sidebar, routes, cards and screens
 * offer. The timeline reports it once the change has applied, when the
 * session has the module's new state, which a read right after asking for
 * the change would miss. It listens on the stream the jobs follow already.
 */
function ModuleStatesWatch() {
  const { refresh } = useSession();
  const reload = () => void refresh();
  useLiveEvents<TimelineEvent>(
    streams.events,
    ["event"],
    (event) => {
      if (event.data.kind === "core.module") {
        reload();
      }
    },
    reload,
  );
  return null;
}

function Frame() {
  const intl = useIntl();
  const shell = useShell();
  const navigate = useNavigate();
  const modules = useActiveModules();
  const allowed = usePermission();
  const jobs = useJobs();
  const { session } = useSession();
  const announcement = useRouteFocus();
  const content = useRef<HTMLElement>(null);
  const scrollsByFocus = useNeedsFocusToScroll(content);
  useDocumentTitle();

  const running = (jobs.data ?? []).filter((j) => !jobDone(j.state)).length;
  const commandShown = useOpenedOnce(shell.commandOpen);
  const jobsShown = useOpenedOnce(shell.jobsOpen);
  const helpShown = useOpenedOnce(shell.shortcutsOpen);
  const docsShown = useOpenedOnce(shell.docsOpen);
  const navShown = useOpenedOnce(shell.navOpen);
  const bindings = useMemo<Binding[]>(
    () => [
      { keys: "mod+k", run: () => shell.setCommandOpen(!shell.commandOpen), global: true },
      { keys: "mod+j", run: () => shell.setJobsOpen(!shell.jobsOpen), global: true },
      {
        keys: "mod+.",
        run: () => {
          if (shell.assistant) {
            shell.setAssistantOpen(!shell.assistantOpen);
          }
        },
        global: true,
      },
      { keys: "shift+?", run: () => shell.setShortcutsOpen(true) },
      { keys: "g h", run: () => void navigate({ to: "/" }) },
      { keys: "g s", run: () => void navigate({ to: "/settings" }) },
      ...moduleCommands(modules, allowed)
        .filter((c) => c.shortcut)
        .map((c) => ({
          keys: c.shortcut ?? "",
          run: () =>
            runContributed(intl, () => c.run({ navigate: (to: string) => void navigate({ to }) })),
        })),
    ],
    [shell, navigate, modules, allowed, intl],
  );
  useShortcuts(bindings);

  return (
    <div className="flex h-dvh flex-col bg-background text-foreground">
      <SkipLinks />
      <ImpersonationBanner />
      {session?.usbStick === "memory" ? (
        <Suspense fallback={null}>
          <MemoryBanner />
        </Suspense>
      ) : null}
      <TopBar runningJobs={running} />
      <div className="flex min-h-0 flex-1">
        <Sidebar />
        <main
          ref={content}
          id="content"
          tabIndex={scrollsByFocus ? 0 : -1}
          className={cn(
            "relative min-w-0 flex-1 overflow-y-auto px-4 py-6 outline-none sm:px-6",
            scrollsByFocus && "focus-visible:focus-ring-inset",
          )}
        >
          <Outlet />
        </main>
        <AssistantDock />
      </div>
      {navShown ? (
        <Suspense fallback={null}>
          <MobileNav />
        </Suspense>
      ) : null}
      {commandShown ? (
        <Suspense fallback={null}>
          <ScreenMessages fallback={null}>
            <WithRests>
              <CommandBar />
            </WithRests>
          </ScreenMessages>
        </Suspense>
      ) : null}
      {jobsShown ? (
        <Suspense fallback={null}>
          <Jobs
            open={shell.jobsOpen}
            onOpenChange={shell.setJobsOpen}
            focusJob={shell.focusedJob}
            footer={
              <Button asChild variant="outline" className="mt-auto self-start">
                <Link to="/jobs" onClick={() => shell.setJobsOpen(false)}>
                  <ListChecks aria-hidden="true" />
                  {intl.formatMessage(messages.jobsAll)}
                </Link>
              </Button>
            }
          />
        </Suspense>
      ) : null}
      {helpShown ? (
        <Suspense fallback={null}>
          <ScreenMessages fallback={null}>
            <WithRests>
              <ShortcutsHelp />
            </WithRests>
          </ScreenMessages>
        </Suspense>
      ) : null}
      {docsShown ? (
        <Suspense fallback={null}>
          <ScreenMessages fallback={null}>
            <DocsSearch />
          </ScreenMessages>
        </Suspense>
      ) : null}
      <AddonEntriesWatch />
      <ModuleStatesWatch />
      <ModuleOverlays />
      <RouteAnnouncer text={announcement} />
      <Toaster />
    </div>
  );
}

/** The shell's shape, shown while the panel loads. */
export function ShellSkeleton() {
  const intl = useIntl();
  return (
    <div
      role="status"
      aria-label={intl.formatMessage(messages.loading)}
      className="flex h-dvh flex-col bg-background"
    >
      <div className="flex h-14 items-center gap-3 border-border border-b bg-card px-4">
        <BrandMark className="h-7" />
        <Skeleton className="h-5 w-24" />
      </div>
      <div className="flex min-h-0 flex-1">
        <div
          className={cn(
            "hidden shrink-0 flex-col gap-3 border-border border-e bg-card p-4 lg:flex",
            sidebarWidth,
          )}
        >
          <Skeleton className="h-5 w-24" />
          <Skeleton className="h-5 w-36" />
          <Skeleton className="h-5 w-28" />
        </div>
        <div className="flex flex-1 flex-col gap-4 p-6">
          <Skeleton className="h-8 w-48" />
          <Skeleton className="h-32 w-full max-w-md" />
        </div>
      </div>
    </div>
  );
}
