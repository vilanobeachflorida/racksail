import { Link, useNavigate, useParams, useSearch } from "@tanstack/react-router";
import {
  ArrowLeftRight,
  Camera,
  Copy,
  LayoutTemplate,
  MoreHorizontal,
  Pause,
  Play,
  RotateCw,
  Square,
  Trash2,
} from "lucide-react";
import { lazy, type ReactNode, Suspense, useEffect, useRef, useState } from "react";
import { useIntl } from "react-intl";
import { AddonFrame } from "@/app/addon-frame";
import { addonEntryKey, useAddonEntries } from "@/app/addons";
import { DetailTabContent, useDetailTabs, useShowOnScreen } from "@/app/contributions";
import { isOn, useModuleStates, usePermission } from "@/app/modules";
import { usePageTitle } from "@/app/page-title";
import { EventTimeline } from "@/app/screens/events/list";
import { useRecordRecent } from "@/app/screens/recent";
import { ResourceHistory } from "@/app/screens/resources/history";
import { type Kind, kindTitle } from "@/app/screens/resources/kinds";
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
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/design/components/ui/tabs";
import { asMachine, type Machine, machinePath } from "../api";
import { useChange } from "../change";
import { m } from "../m";
import {
  MachineState,
  powerActions,
  type RunAction,
  TypeBadge,
  useKindActions,
  VmsScreen,
} from "../shared";
import { DevicesTab } from "./machine/devices";
import { MigrateDialog } from "./machine/migrate";
import { OverviewTab } from "./machine/overview";
import { SettingsTab } from "./machine/settings";
import { SnapshotsTab } from "./machine/snapshots";
import { SaveTemplateDialog } from "./machine/template";
import { powerLabels } from "./machines";

// The console brings the terminal, which only its tab needs.
const ConsoleTab = lazy(() =>
  import("../console/console").then((loaded) => ({ default: loaded.ConsoleTab })),
);

export const machineTabs = [
  "overview",
  "console",
  "snapshots",
  "devices",
  "settings",
  "history",
  "events",
] as const;
type OwnTab = (typeof machineTabs)[number];

const powerIcons: Record<string, ReactNode> = {
  start: <Play aria-hidden="true" />,
  resume: <Play aria-hidden="true" />,
  stop: <Square aria-hidden="true" />,
  restart: <RotateCw aria-hidden="true" />,
  pause: <Pause aria-hidden="true" />,
};

/**
 * Runs what the command bar asks for with ?action=: one of the machine's
 * actions, or its delete, through the same preview as its buttons.
 */
function useAskedAction(
  kind: Kind,
  machine: Machine | undefined,
  run: RunAction,
  onDeleted: () => void,
) {
  const navigate = useNavigate();
  const allowed = usePermission();
  const search = useSearch({ strict: false }) as { action?: unknown; tab?: unknown };
  const asked = typeof search.action === "string" ? search.action : "";
  const handled = useRef("");
  useEffect(() => {
    if (!asked) {
      handled.current = "";
      return;
    }
    if (!machine || handled.current === asked) {
      return;
    }
    handled.current = asked;
    void navigate({
      to: machinePath(machine.id),
      search: typeof search.tab === "string" ? { tab: search.tab } : {},
      replace: true,
    });
    if (machine.deletedAt) {
      return;
    }
    if (asked === "delete" && allowed(`${kind.name}.delete`)) {
      run(kind, [machine], undefined, onDeleted);
    } else if (
      (kind.actions ?? []).some((a) => a.name === asked) &&
      allowed(`${kind.name}.${asked}`)
    ) {
      run(kind, [machine], asked);
    }
  }, [asked, kind, machine, navigate, allowed, run, onDeleted, search.tab]);
}

function MachineDetail({ kind, isoKind, id }: { kind: Kind; isoKind: Kind; id: string }) {
  const intl = useIntl();
  const navigate = useNavigate();
  const states = useModuleStates();
  const allowed = usePermission();
  const search = useSearch({ strict: false }) as { tab?: unknown };
  const resource = useResource(kind, id);
  const { run, dialog } = useKindActions();
  const change = useChange();
  const [migrating, setMigrating] = useState(false);
  const [saving, setSaving] = useState(false);
  const moduleTabs = useDetailTabs(kind.name);
  const addonTabs = useAddonEntries("ui.tab").filter((e) => e.ui.kind === kind.name);
  const machine = resource.data ? asMachine(resource.data) : undefined;
  const toList = () => void navigate({ to: "/vms" });
  useAskedAction(kind, machine, run, toList);
  useShowOnScreen(machine ? { kind: kind.name, resource: machine } : null);
  usePageTitle(
    machine?.spec.name,
    machine ? `${machine.spec.name} · ${kindTitle(intl, kind)}` : undefined,
  );
  useRecordRecent(
    machine
      ? { path: machinePath(machine.id), title: machine.spec.name, what: kindTitle(intl, kind) }
      : null,
  );
  const keys = [
    ...machineTabs,
    ...moduleTabs.map((t) => t.key),
    ...addonTabs.map((e) => addonEntryKey(e)),
  ];
  const tab = typeof search.tab === "string" && keys.includes(search.tab) ? search.tab : "overview";
  if (resource.isPending) {
    return <Skeleton className="h-96 w-full" />;
  }
  if (resource.isError || !machine) {
    if (isMissing(resource.error)) {
      return (
        <EmptyState
          headingLevel={1}
          title={intl.formatMessage(m("vms.machine.notFound"))}
          description={intl.formatMessage(m("vms.machine.notFoundHelp"))}
          action={
            <Button asChild variant="outline">
              <Link activeOptions={{ exact: true }} to="/vms">
                {intl.formatMessage(m("vms.machine.back"))}
              </Link>
            </Button>
          }
        />
      );
    }
    return (
      <ErrorState
        title={intl.formatMessage(m("vms.machine.failed"))}
        error={resource.error}
        headingLevel={1}
        onRetry={() => void resource.refetch()}
      />
    );
  }
  const s = machine.spec;
  const may = (operation: string) => allowed(`${kind.name}.${operation}`);
  const power = powerActions(machine).filter((a) => may(a));
  const gone = Boolean(machine.deletedAt);
  const own = (t: OwnTab) => intl.formatMessage(m(`vms.machine.tab.${t}`));
  return (
    <div className="mx-auto flex max-w-6xl flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex min-w-0 flex-col gap-2">
          <p className="text-muted-foreground text-sm">{kindTitle(intl, kind)}</p>
          <h1 className="break-words font-semibold text-2xl">{s.name}</h1>
          <div className="flex flex-wrap items-center gap-3">
            <TypeBadge type={s.type} />
            <MachineState machine={machine} />
          </div>
          {s.description ? <p className="text-muted-foreground">{s.description}</p> : null}
        </div>
        {gone ? null : (
          <div className="flex flex-wrap gap-2">
            {power.map((action, i) => (
              <Button
                key={action}
                variant={
                  i === 0 && (action === "start" || action === "resume") ? "default" : "outline"
                }
                onClick={() => run(kind, [machine], action)}
              >
                {powerIcons[action]}
                {intl.formatMessage(powerLabels[action as keyof typeof powerLabels])}
              </Button>
            ))}
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <Button
                  variant="outline"
                  size="icon"
                  aria-label={intl.formatMessage(m("vms.machine.more"))}
                >
                  <MoreHorizontal aria-hidden="true" />
                </Button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end">
                {may("snapshot") ? (
                  <DropdownMenuItem onSelect={() => run(kind, [machine], "snapshot")}>
                    <Camera aria-hidden="true" />
                    {intl.formatMessage(m("vms.machine.snapshot"))}
                  </DropdownMenuItem>
                ) : null}
                {may("create") ? (
                  <DropdownMenuItem asChild>
                    <Link to="/vms/machines/new" search={{ clone: machine.id }}>
                      <Copy aria-hidden="true" />
                      {intl.formatMessage(m("vms.machine.clone"))}
                    </Link>
                  </DropdownMenuItem>
                ) : null}
                {allowed("vms.template.create") ? (
                  <DropdownMenuItem onSelect={() => setSaving(true)}>
                    <LayoutTemplate aria-hidden="true" />
                    {intl.formatMessage(m("vms.machine.saveTemplate"))}
                  </DropdownMenuItem>
                ) : null}
                {isOn(states, "cluster") && may("migrate") ? (
                  <DropdownMenuItem onSelect={() => setMigrating(true)}>
                    <ArrowLeftRight aria-hidden="true" />
                    {intl.formatMessage(m("vms.machine.migrate"))}
                  </DropdownMenuItem>
                ) : null}
                {may("delete") ? (
                  <>
                    <DropdownMenuSeparator />
                    <DropdownMenuItem
                      destructive
                      onSelect={() => run(kind, [machine], undefined, toList)}
                    >
                      <Trash2 aria-hidden="true" />
                      {intl.formatMessage(m("vms.machine.delete"))}
                    </DropdownMenuItem>
                  </>
                ) : null}
              </DropdownMenuContent>
            </DropdownMenu>
          </div>
        )}
      </header>
      {gone ? <Alert tone="warning">{intl.formatMessage(m("vms.machine.removing"))}</Alert> : null}
      <Tabs
        value={tab}
        onValueChange={(next) =>
          void navigate({ to: machinePath(machine.id), search: { tab: next }, replace: true })
        }
        className="flex flex-col"
      >
        <TabsList aria-label={intl.formatMessage(m("vms.machine.sections"))}>
          {machineTabs.map((t) => (
            <TabsTrigger key={t} value={t}>
              {own(t)}
            </TabsTrigger>
          ))}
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
        <TabsContent value="overview">
          <OverviewTab machine={machine} />
        </TabsContent>
        <TabsContent value="console">
          {tab === "console" ? (
            <Suspense fallback={<Skeleton className="h-96 w-full" />}>
              <ConsoleTab kind={kind} machine={machine} run={run} />
            </Suspense>
          ) : null}
        </TabsContent>
        <TabsContent value="snapshots">
          <SnapshotsTab kind={kind} machine={machine} run={run} change={change} />
        </TabsContent>
        <TabsContent value="devices">
          {tab === "devices" ? (
            <DevicesTab kind={kind} isoKind={isoKind} machine={machine} change={change} />
          ) : null}
        </TabsContent>
        <TabsContent value="settings">
          {tab === "settings" ? <SettingsTab kind={kind} machine={machine} /> : null}
        </TabsContent>
        <TabsContent value="history">
          {tab === "history" ? <ResourceHistory kind={kind} resource={machine} /> : null}
        </TabsContent>
        <TabsContent value="events" className="flex flex-col gap-3">
          {tab === "events" ? (
            <>
              <EventTimeline
                filters={{ subject: machine.id }}
                emptyTitle={intl.formatMessage(m("vms.machine.noEvents"))}
              />
              <Button asChild variant="link" className="self-start">
                <Link to="/events" search={{ subject: machine.id }}>
                  {intl.formatMessage(m("vms.machine.allEvents"))}
                </Link>
              </Button>
            </>
          ) : null}
        </TabsContent>
        {moduleTabs.map((t) => (
          <TabsContent key={t.key} value={t.key}>
            <DetailTabContent tab={t} context={{ kind: kind.name, resource: machine }} />
          </TabsContent>
        ))}
        {addonTabs.map((entry) => (
          <TabsContent key={addonEntryKey(entry)} value={addonEntryKey(entry)}>
            <AddonFrame
              addon={entry.addon}
              path={entry.ui.path ?? ""}
              title={entry.ui.label}
              params={{ resource: machine.id }}
              className="h-96"
            />
          </TabsContent>
        ))}
      </Tabs>
      {migrating ? (
        <MigrateDialog
          kind={kind}
          machine={machine}
          change={change}
          onClose={() => setMigrating(false)}
        />
      ) : null}
      {saving ? (
        <SaveTemplateDialog machine={machine} change={change} onClose={() => setSaving(false)} />
      ) : null}
      {dialog}
      {change.dialog}
    </div>
  );
}

/** /vms/machines/<id>: a machine, its console, snapshots, devices and settings. */
export default function MachineScreen() {
  const { id } = useParams({ strict: false }) as { id?: string };
  return (
    <VmsScreen>
      {(kinds) => (id ? <MachineDetail kind={kinds.machine} isoKind={kinds.iso} id={id} /> : null)}
    </VmsScreen>
  );
}
