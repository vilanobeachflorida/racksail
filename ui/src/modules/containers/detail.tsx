import { Link, useNavigate, useRouterState, useSearch } from "@tanstack/react-router";
import { MoreHorizontal, Trash2 } from "lucide-react";
import { type ReactNode, useEffect, useRef, useState } from "react";
import { useIntl } from "react-intl";
import { AddonFrame } from "@/app/addon-frame";
import { addonEntryKey, useAddonEntries } from "@/app/addons";
import { DetailTabContent, useDetailTabs, useShowOnScreen } from "@/app/contributions";
import { isOn, useModuleStates, usePermission } from "@/app/modules";
import { usePageTitle } from "@/app/page-title";
import { ScreenSkeleton } from "@/app/screens/catalog";
import { EventTimeline } from "@/app/screens/events/list";
import { resourceMessages as rm } from "@/app/screens/messages";
import { useRecordRecent } from "@/app/screens/recent";
import { useResourceChanges } from "@/app/screens/resources/actions";
import { ResourceHistory } from "@/app/screens/resources/history";
import {
  actionTitle,
  commonStatus,
  type Kind,
  type KindAction,
  kindNoun,
  kindNouns,
  kindTitle,
  phaseOf,
  type Resource,
  resourcePath,
  resourceTitle,
  useKinds,
} from "@/app/screens/resources/kinds";
import { ModuleOff } from "@/app/screens/resources/layout";
import { isMissing, useResource } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/design/components/ui/overlay";
import { ErrorState } from "@/design/components/ui/states";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/design/components/ui/tabs";
import { codedText } from "@/lib/coded";
import { messages as m } from "./messages";

/** A tab of an app's or a stack's screen. */
export interface WorkloadTab {
  value: string;
  label: string;
  content: ReactNode;
}

/** What the screen's parts can do: switch tabs, and run an action through its preview. */
export interface WorkloadControls {
  show: (tab: string) => void;
  launch: (action: KindAction) => void;
}

/** What an app's or a stack's screen shows above its tabs, and in them. */
export interface WorkloadView {
  /** The line under the name, such as the app's image. */
  subtitle?: ReactNode;
  /** The state at a glance: badges beside the owner. */
  badges: ReactNode;
  /** The one action the screen leads with, when there is one. */
  primary?: ReactNode;
  /** Actions the menu doesn't offer, as the primary one runs. */
  skip?: readonly string[];
  tabs: WorkloadTab[];
}

/** Who a resource belongs to, in words. */
export function OwnerText({ resource }: { resource: Resource }) {
  const intl = useIntl();
  return (
    <span className="text-muted-foreground text-sm">
      {resource.scope.level === "server"
        ? intl.formatMessage(m.ownerServer)
        : intl.formatMessage(m.ownerAccount, { name: resource.scope.id ?? "" })}
    </span>
  );
}

/** The tab a path or ?tab= asks for: edit opens the settings. */
function askedTab(pathname: string, search: { tab?: unknown }): string {
  if (pathname.endsWith("/edit")) {
    return "settings";
  }
  return typeof search.tab === "string" ? search.tab : "overview";
}

/**
 * The frame of an app's or a stack's screen: its name and state, the
 * actions the person may take, which go through the change preview, and
 * its tabs, followed by those other modules and add-ons add to its kind,
 * and its history and events. It loads the resource the path names and
 * keeps it current, and says so when it's gone. The command bar opens it
 * with ?action= to run one of the actions, and ?tab= picks a tab.
 */
export function WorkloadScreen({
  kindName,
  id,
  view,
}: {
  kindName: string;
  id: string | undefined;
  /** What the screen shows of the resource, once it loaded. */
  view: (kind: Kind, resource: Resource, controls: WorkloadControls) => WorkloadView;
}) {
  const intl = useIntl();
  const kinds = useKinds();
  const states = useModuleStates();
  const kind = kinds.data?.find((k) => k.name === kindName);
  const resource = useResource(kind, id);
  const title = kind && resource.data ? resourceTitle(kind, resource.data) : undefined;
  usePageTitle(title, title && kind ? `${title} · ${kindTitle(intl, kind)}` : undefined);
  if (kinds.isPending) {
    return <ScreenSkeleton />;
  }
  if (!isOn(states, "containers") || !kind) {
    return <ModuleOff module="containers" />;
  }
  if (resource.isPending) {
    return <ScreenSkeleton />;
  }
  if (resource.isError) {
    if (isMissing(resource.error)) {
      return (
        <div className="mx-auto flex max-w-xl flex-col items-start gap-4 py-12">
          <h1 className="font-semibold text-2xl">
            {intl.formatMessage(rm.goneTitle, { kind: kindNoun(intl, kind) })}
          </h1>
          <p className="text-muted-foreground">{intl.formatMessage(rm.goneBody)}</p>
          <Button asChild>
            <Link activeOptions={{ exact: true }} to="/containers">
              {intl.formatMessage(rm.goneBack, { kinds: kindNouns(intl, kind) })}
            </Link>
          </Button>
        </div>
      );
    }
    return (
      <ErrorState
        title={intl.formatMessage(rm.resourceFailed, { kind: kindNoun(intl, kind) })}
        error={resource.error}
        headingLevel={1}
        onRetry={() => void resource.refetch()}
      />
    );
  }
  return <Loaded kind={kind} resource={resource.data} view={view} />;
}

function Loaded({
  kind,
  resource,
  view,
}: {
  kind: Kind;
  resource: Resource;
  view: (kind: Kind, resource: Resource, controls: WorkloadControls) => WorkloadView;
}) {
  const intl = useIntl();
  const navigate = useNavigate();
  const allowed = usePermission();
  const changes = useResourceChanges();
  const pathname = useRouterState({ select: (s) => s.location.pathname });
  const search = useSearch({ strict: false }) as { tab?: unknown; action?: unknown };
  const [tab, setTab] = useState(() => askedTab(pathname, search));
  // Other modules' tabs follow the screen's own, which this module shows itself.
  const moduleTabs = useDetailTabs(kind.name).filter((t) => t.module.id !== "containers");
  const addonTabs = useAddonEntries("ui.tab").filter((e) => e.ui.kind === kind.name);
  const path = resourcePath(kind, resource.id);
  useShowOnScreen({ kind: kind.name, resource });
  useRecordRecent({ path, title: resourceTitle(kind, resource), what: kindTitle(intl, kind) });
  // The command bar and the inbox open the screen with ?action= to run one
  // of the actions, or delete it, through the same preview.
  const asked = typeof search.action === "string" ? search.action : "";
  const handled = useRef("");
  useEffect(() => {
    if (!asked) {
      handled.current = "";
      return;
    }
    if (handled.current === asked) {
      return;
    }
    handled.current = asked;
    void navigate({ to: path, replace: true });
    if (resource.deletedAt) {
      return;
    }
    if (asked === "delete" && allowed(`${kind.name}.delete`)) {
      changes.launch({
        kind,
        resources: [resource],
        onApplied: () => void navigate({ to: "/containers" }),
      });
      return;
    }
    const action = (kind.actions ?? []).find((a) => a.name === asked);
    if (action && allowed(`${kind.name}.${action.name}`)) {
      changes.launch({ kind, resources: [resource], action });
    }
  }, [asked, kind, resource, navigate, allowed, changes, path]);

  const run = (action: KindAction) => changes.launch({ kind, resources: [resource], action });
  // Leaving the settings opened at <id>/edit leaves that address too, for
  // the screen's own with the tab moved to, so reloading shows that tab.
  const show = (next: string) => {
    setTab(next);
    if (next !== "settings" && pathname.endsWith("/edit")) {
      void navigate({ to: path, search: next === "overview" ? {} : { tab: next }, replace: true });
    }
  };
  const shown = view(kind, resource, { show, launch: run });
  const deleting = Boolean(resource.deletedAt);
  const status = commonStatus(resource);
  const phase = phaseOf(resource);
  const behind = !deleting && (status.observedGeneration ?? 0) < resource.generation;
  const skip = new Set(shown.skip ?? []);
  const menu = (kind.actions ?? []).filter(
    (a) => !skip.has(a.name) && allowed(`${kind.name}.${a.name}`),
  );
  const mayDelete = allowed(`${kind.name}.delete`);
  return (
    <div className="mx-auto flex max-w-5xl flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex min-w-0 flex-col gap-1">
          <p className="text-muted-foreground text-sm">{kindTitle(intl, kind)}</p>
          <h1 className="break-words font-semibold text-2xl" translate="no">
            {resourceTitle(kind, resource)}
          </h1>
          {shown.subtitle ? <div className="text-muted-foreground">{shown.subtitle}</div> : null}
          <div className="flex flex-wrap items-center gap-x-3 gap-y-1">
            {shown.badges}
            <OwnerText resource={resource} />
          </div>
        </div>
        {deleting ? null : (
          <div className="flex flex-wrap gap-2">
            {shown.primary}
            {menu.length > 0 || mayDelete ? (
              <DropdownMenu>
                <DropdownMenuTrigger asChild>
                  <Button variant="outline">
                    <MoreHorizontal aria-hidden="true" />
                    {intl.formatMessage(rm.actions)}
                  </Button>
                </DropdownMenuTrigger>
                <DropdownMenuContent align="end">
                  {menu.map((a) => (
                    <DropdownMenuItem key={a.name} onSelect={() => run(a)}>
                      {actionTitle(intl, kind, a)}
                    </DropdownMenuItem>
                  ))}
                  {mayDelete ? (
                    <>
                      {menu.length > 0 ? <DropdownMenuSeparator /> : null}
                      <DropdownMenuItem
                        onSelect={() =>
                          changes.launch({
                            kind,
                            resources: [resource],
                            onApplied: () => void navigate({ to: "/containers" }),
                          })
                        }
                      >
                        <Trash2 aria-hidden="true" />
                        {intl.formatMessage(rm.delete)}
                      </DropdownMenuItem>
                    </>
                  ) : null}
                </DropdownMenuContent>
              </DropdownMenu>
            ) : null}
          </div>
        )}
      </header>

      {deleting ? <Alert tone="warning">{intl.formatMessage(rm.beingRemoved)}</Alert> : null}
      {behind ? <Alert tone="info">{intl.formatMessage(rm.applyingLatest)}</Alert> : null}
      {status.message && (phase === "failed" || phase === "degraded") ? (
        <Alert
          tone={phase === "failed" ? "danger" : "warning"}
          title={intl.formatMessage(rm.phase, { phase })}
        >
          {codedText(intl, status)}
        </Alert>
      ) : null}

      <Tabs value={tab} onValueChange={show} className="flex flex-col">
        <TabsList aria-label={intl.formatMessage(rm.sections)} className="flex-wrap">
          {shown.tabs.map((t) => (
            <TabsTrigger key={t.value} value={t.value}>
              {t.label}
            </TabsTrigger>
          ))}
          <TabsTrigger value="history">{intl.formatMessage(rm.tabHistory)}</TabsTrigger>
          <TabsTrigger value="events">{intl.formatMessage(rm.tabEvents)}</TabsTrigger>
          {moduleTabs.map((t) => (
            <TabsTrigger key={t.key} value={t.key}>
              {intl.formatMessage(t.title)}
            </TabsTrigger>
          ))}
          {addonTabs.map((entry) => (
            <TabsTrigger key={addonEntryKey(entry)} value={addonEntryKey(entry)}>
              {entry.ui.label}
            </TabsTrigger>
          ))}
        </TabsList>
        {shown.tabs.map((t) => (
          <TabsContent key={t.value} value={t.value} className="flex flex-col gap-4">
            {t.content}
          </TabsContent>
        ))}
        <TabsContent value="history">
          <ResourceHistory kind={kind} resource={resource} />
        </TabsContent>
        <TabsContent value="events" className="flex flex-col gap-3">
          <EventTimeline
            filters={{ subject: resource.id }}
            emptyTitle={intl.formatMessage(rm.noEvents)}
          />
          <Button asChild variant="link" className="self-start">
            <Link to="/events" search={{ subject: resource.id }}>
              {intl.formatMessage(rm.allEvents)}
            </Link>
          </Button>
        </TabsContent>
        {moduleTabs.map((t) => (
          <TabsContent key={t.key} value={t.key}>
            <DetailTabContent tab={t} context={{ kind: kind.name, resource }} />
          </TabsContent>
        ))}
        {addonTabs.map((entry) => (
          <TabsContent key={addonEntryKey(entry)} value={addonEntryKey(entry)}>
            <AddonFrame
              addon={entry.addon}
              path={entry.ui.path ?? ""}
              title={entry.ui.label}
              params={{ resource: resource.id }}
              className="h-96"
            />
          </TabsContent>
        ))}
      </Tabs>
      {changes.dialog}
    </div>
  );
}

/**
 * The button of an action, as the screen's primary one: it runs through
 * the change preview like the menu's.
 */
export function ActionButton({
  kind,
  resource,
  name,
  icon,
  launch,
}: {
  kind: Kind;
  resource: Resource;
  name: string;
  icon: ReactNode;
  launch: (action: KindAction) => void;
}) {
  const intl = useIntl();
  const allowed = usePermission();
  const action = (kind.actions ?? []).find((a) => a.name === name);
  if (!action || !allowed(`${kind.name}.${name}`) || resource.deletedAt) {
    return null;
  }
  return (
    <Button aria-haspopup="dialog" onClick={() => launch(action)}>
      {icon}
      {actionTitle(intl, kind, action)}
    </Button>
  );
}

/** A term and its value, as the overview's facts list them. */
export function Fact({ term, children }: { term: string; children: ReactNode }) {
  return (
    <div className="contents">
      <dt className="font-medium text-muted-foreground text-sm">{term}</dt>
      <dd className="min-w-0 text-sm">{children}</dd>
    </div>
  );
}

/** Facts in two columns, terms first. */
export function Facts({ children }: { children: ReactNode }) {
  return <dl className="grid gap-x-6 gap-y-3 sm:grid-cols-[minmax(10rem,auto)_1fr]">{children}</dl>;
}
