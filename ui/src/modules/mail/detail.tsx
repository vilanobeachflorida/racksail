import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import { MoreHorizontal, Pencil, Trash2 } from "lucide-react";
import { type ReactNode, useEffect, useRef } from "react";
import { useIntl } from "react-intl";
import { AddonFrame } from "@/app/addon-frame";
import { addonEntryKey, useAddonEntries } from "@/app/addons";
import { DetailTabContent, useDetailTabs, useShowOnScreen } from "@/app/contributions";
import { usePermission } from "@/app/modules";
import { usePageTitle } from "@/app/page-title";
import { EventTimeline } from "@/app/screens/events/list";
import { resourceMessages as rm } from "@/app/screens/messages";
import { useRecordRecent } from "@/app/screens/recent";
import { ResourceHistory } from "@/app/screens/resources/history";
import { actionTitle, kindTitle, type Resource } from "@/app/screens/resources/kinds";
import { PhaseBadge } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/design/components/ui/overlay";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/design/components/ui/tabs";
import { codedText } from "@/lib/coded";
import { phaseOf, useKind, useMailActions } from "./parts";

/** A tab of a mail resource's screen. */
export interface ScreenTab {
  value: string;
  title: string;
  content: ReactNode;
}

/** A further item of a resource's actions menu, such as opening it in webmail. */
export interface MenuItem {
  key: string;
  label: string;
  onSelect: () => void;
}

/**
 * The screen of one of the module's resources, as the panel's own screens
 * are laid out: its kind, name and state, its main action, changing its
 * settings, its kind's actions and deleting it, then its tabs, followed by
 * its history, its events and the tabs other modules and add-ons add. The
 * command bar's ?action= opens one of its actions, or the delete, here.
 */
export function ResourceScreen({
  kind: kindName,
  resource,
  title,
  subtitle,
  badges,
  primary,
  menu = [],
  hidden = [],
  tabs,
  back,
  listPath,
}: {
  kind: string;
  resource: Resource;
  title: string;
  subtitle?: ReactNode;
  badges?: ReactNode;
  /** The screen's one primary action. */
  primary?: ReactNode;
  menu?: readonly MenuItem[];
  /** The kind's actions the screen offers elsewhere, such as on one of its tabs. */
  hidden?: readonly string[];
  tabs: readonly ScreenTab[];
  back: ReactNode;
  /** Where the resource's list is, which deleting it goes back to. */
  listPath: string;
}) {
  const intl = useIntl();
  const navigate = useNavigate();
  const allowed = usePermission();
  const kind = useKind(kindName);
  const actions = useMailActions();
  const moduleTabs = useDetailTabs(kindName);
  const addonTabs = useAddonEntries("ui.tab").filter((e) => e.ui.kind === kindName);
  const path = `/mail/${kind?.plural ?? ""}/${resource.id}`;
  const may = (operation: string) => allowed(`${kindName}.${operation}`);
  useShowOnScreen({ kind: kindName, resource });
  usePageTitle(title, kind ? `${title} · ${kindTitle(intl, kind)}` : title);
  useRecordRecent(kind ? { path, title, what: kindTitle(intl, kind) } : null);

  // The command bar opens the screen with ?action= to run one of the
  // resource's actions, or delete it, through the same preview.
  const search = useSearch({ strict: false }) as { action?: unknown; tab?: unknown };
  const asked = typeof search.action === "string" ? search.action : "";
  const handled = useRef("");
  const { launch } = actions;
  useEffect(() => {
    if (!asked) {
      handled.current = "";
      return;
    }
    if (!kind || handled.current === asked) {
      return;
    }
    handled.current = asked;
    void navigate({ to: path, replace: true });
    if (resource.deletedAt) {
      return;
    }
    if (asked === "delete" && allowed(`${kindName}.delete`)) {
      launch(kindName, resource, undefined, () => void navigate({ to: listPath }));
      return;
    }
    if ((kind.actions ?? []).some((a) => a.name === asked) && allowed(`${kindName}.${asked}`)) {
      launch(kindName, resource, asked);
    }
  }, [asked, kind, kindName, resource, navigate, path, allowed, launch, listPath]);

  const phase = phaseOf(resource);
  const deleting = Boolean(resource.deletedAt);
  const status = (resource.status ?? {}) as {
    message?: string;
    code?: string;
    params?: Record<string, unknown>;
    observedGeneration?: number;
  };
  const behind = !deleting && (status.observedGeneration ?? 0) < resource.generation;
  const kindActions = (kind?.actions ?? []).filter((a) => may(a.name) && !hidden.includes(a.name));
  const shownTab =
    typeof search.tab === "string" &&
    [...tabs.map((x) => x.value), "history", "events"].includes(search.tab)
      ? search.tab
      : (tabs[0]?.value ?? "history");
  return (
    <div className="mx-auto flex max-w-6xl flex-col gap-6">
      {back}
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex min-w-0 flex-col gap-1">
          <p className="text-muted-foreground text-sm">{kind ? kindTitle(intl, kind) : ""}</p>
          <h1 className="break-words font-semibold text-2xl">{title}</h1>
          {subtitle ? <p className="text-muted-foreground">{subtitle}</p> : null}
          <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
            <PhaseBadge phase={phase} />
            {badges}
          </div>
        </div>
        {deleting ? null : (
          <div className="flex flex-wrap gap-2">
            {primary}
            {may("update") ? (
              <Button asChild variant="outline">
                <Link to={`${path}/edit`}>
                  <Pencil aria-hidden="true" />
                  {intl.formatMessage(rm.edit)}
                </Link>
              </Button>
            ) : null}
            {kindActions.length > 0 || menu.length > 0 || may("delete") ? (
              <DropdownMenu>
                <DropdownMenuTrigger asChild>
                  <Button variant="outline">
                    <MoreHorizontal aria-hidden="true" />
                    {intl.formatMessage(rm.actions)}
                  </Button>
                </DropdownMenuTrigger>
                <DropdownMenuContent align="end">
                  {menu.map((item) => (
                    <DropdownMenuItem key={item.key} onSelect={item.onSelect}>
                      {item.label}
                    </DropdownMenuItem>
                  ))}
                  {kind
                    ? kindActions.map((a) => (
                        <DropdownMenuItem
                          key={a.name}
                          onSelect={() => actions.launch(kindName, resource, a.name)}
                        >
                          {actionTitle(intl, kind, a)}
                        </DropdownMenuItem>
                      ))
                    : null}
                  {may("delete") ? (
                    <>
                      <DropdownMenuSeparator />
                      <DropdownMenuItem
                        destructive
                        onSelect={() =>
                          actions.launch(
                            kindName,
                            resource,
                            undefined,
                            () => void navigate({ to: listPath }),
                          )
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

      <Tabs
        value={shownTab}
        onValueChange={(tab) =>
          void navigate({ to: path, search: tab === tabs[0]?.value ? {} : { tab }, replace: true })
        }
        className="flex flex-col"
      >
        <TabsList aria-label={intl.formatMessage(rm.sections)}>
          {tabs.map((tab) => (
            <TabsTrigger key={tab.value} value={tab.value}>
              {tab.title}
            </TabsTrigger>
          ))}
          <TabsTrigger value="history">{intl.formatMessage(rm.tabHistory)}</TabsTrigger>
          <TabsTrigger value="events">{intl.formatMessage(rm.tabEvents)}</TabsTrigger>
          {moduleTabs.map((tab) => (
            <TabsTrigger key={tab.key} value={tab.key}>
              {intl.formatMessage(tab.title)}
            </TabsTrigger>
          ))}
          {addonTabs.map((entry) => (
            <TabsTrigger key={addonEntryKey(entry)} value={addonEntryKey(entry)}>
              {entry.ui.label}
            </TabsTrigger>
          ))}
        </TabsList>
        {tabs.map((tab) => (
          <TabsContent key={tab.value} value={tab.value} className="flex flex-col gap-4">
            {tab.content}
          </TabsContent>
        ))}
        <TabsContent value="history">
          {kind ? <ResourceHistory kind={kind} resource={resource} /> : null}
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
        {moduleTabs.map((tab) => (
          <TabsContent key={tab.key} value={tab.key}>
            <DetailTabContent tab={tab} context={{ kind: kindName, resource }} />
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
      {actions.dialog}
    </div>
  );
}
