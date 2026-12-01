import { Link, useNavigate, useSearch } from "@tanstack/react-router";
import {
  Camera,
  Copy,
  Cpu,
  Disc3,
  Import,
  LayoutTemplate,
  MonitorCog,
  MoreHorizontal,
  Plus,
  SquareTerminal,
  Trash2,
} from "lucide-react";
import { useEffect, useMemo } from "react";
import { type IntlShape, useIntl } from "react-intl";
import { useShowOnScreen } from "@/app/contributions";
import { usePermission } from "@/app/modules";
import { type Kind, phaseOf } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import { DataTable } from "@/design/components/data-table/data-table";
import type { Column } from "@/design/components/data-table/model";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/design/components/ui/overlay";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { type Formatters, useFormat } from "@/lib/format";
import { asMachine, type Machine, machinePath } from "../api";
import { consolePermission } from "../console/console";
import { m } from "../m";
import {
  MachineState,
  powerActions,
  type RunAction,
  TypeBadge,
  useKindActions,
  VmsScreen,
} from "../shared";

/** The first address a machine's guest reports, IPv4 before IPv6. */
export function firstAddress(machine: Machine): string | undefined {
  const all = machine.status?.addresses ?? [];
  return (all.find((a) => !a.address.includes(":")) ?? all[0])?.address;
}

/** The words of a power action, as its button says it. */
export const powerLabels = {
  start: m("vms.power.start"),
  resume: m("vms.power.resume"),
  stop: m("vms.power.stop"),
  restart: m("vms.power.restart"),
  pause: m("vms.power.pause"),
} as const;

const states = ["running", "stopped", "paused", "error", "missing"] as const;

function machineColumns(
  intl: IntlShape,
  f: Formatters,
  kind: Kind,
  allowed: (permission: string) => boolean,
  run: RunAction,
): Column<Machine>[] {
  const may = (operation: string) => allowed(`${kind.name}.${operation}`);
  return [
    {
      id: "name",
      header: intl.formatMessage(m("vms.machines.name")),
      value: (r) => r.spec.name,
      sortable: true,
      filter: "text",
      width: "minmax(14rem, 2fr)",
      cell: (r) => (
        <div className="flex min-w-0 flex-col gap-0.5">
          <Link
            to={machinePath(r.id)}
            className="truncate font-medium hover:underline focus-visible:focus-ring"
          >
            {r.spec.name}
          </Link>
          {r.spec.description ? (
            <span className="truncate text-muted-foreground text-xs">{r.spec.description}</span>
          ) : null}
        </div>
      ),
    },
    {
      id: "type",
      header: intl.formatMessage(m("vms.machines.kind")),
      value: (r) => r.spec.type,
      sortable: true,
      filter: {
        options: [
          { value: "vm", label: intl.formatMessage(m("vms.type.vm")) },
          { value: "container", label: intl.formatMessage(m("vms.type.container")) },
        ],
      },
      width: "minmax(9rem, 1fr)",
      cell: (r) => <TypeBadge type={r.spec.type} />,
      hideable: true,
    },
    {
      id: "state",
      header: intl.formatMessage(m("vms.machines.state")),
      value: (r) => r.status?.state ?? "",
      sortable: true,
      filter: {
        options: states.map((s) => ({
          value: s,
          label: intl.formatMessage(m(`vms.state.${s}`)),
        })),
      },
      width: "minmax(9rem, 1fr)",
      cell: (r) => <MachineState machine={r} />,
    },
    {
      id: "cpus",
      header: intl.formatMessage(m("vms.machines.cpus")),
      value: (r) => r.spec.cpus,
      sortable: true,
      align: "end",
      width: "6rem",
      cell: (r) => <span className="tabular-nums">{f.number(r.spec.cpus)}</span>,
      hideable: true,
    },
    {
      id: "memory",
      header: intl.formatMessage(m("vms.machines.memory")),
      value: (r) => r.spec.memoryMB,
      sortable: true,
      align: "end",
      width: "8rem",
      cell: (r) => (
        <span className="tabular-nums">{f.bytes(r.spec.memoryMB * 1048576, { binary: true })}</span>
      ),
      hideable: true,
    },
    {
      id: "address",
      header: intl.formatMessage(m("vms.machines.address")),
      value: (r) => firstAddress(r),
      sortable: true,
      filter: "text",
      width: "minmax(9rem, 1fr)",
      cell: (r) => {
        const address = firstAddress(r);
        return address ? (
          <code className="font-mono text-xs">{address}</code>
        ) : (
          <span className="text-muted-foreground">
            {intl.formatMessage(m("vms.machines.noAddress"))}
          </span>
        );
      },
      hideable: true,
    },
    {
      id: "actions",
      header: intl.formatMessage(m("vms.machines.actions")),
      width: "4rem",
      align: "end",
      hideable: false,
      cell: (r) => {
        const power = powerActions(r).filter((a) => may(a));
        const running = r.status?.state === "running";
        return (
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <Button
                variant="ghost"
                size="icon-sm"
                aria-label={intl.formatMessage(m("vms.machines.rowActions"), {
                  name: r.spec.name,
                })}
              >
                <MoreHorizontal aria-hidden="true" />
              </Button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              {running && allowed(consolePermission) ? (
                <DropdownMenuItem asChild>
                  <Link to={machinePath(r.id)} search={{ tab: "console" }}>
                    <SquareTerminal aria-hidden="true" />
                    {intl.formatMessage(m("vms.machine.tab.console"))}
                  </Link>
                </DropdownMenuItem>
              ) : null}
              {power.map((action) => (
                <DropdownMenuItem key={action} onSelect={() => run(kind, [r], action)}>
                  {intl.formatMessage(powerLabels[action as keyof typeof powerLabels])}
                </DropdownMenuItem>
              ))}
              {may("snapshot") && !r.deletedAt ? (
                <DropdownMenuItem onSelect={() => run(kind, [r], "snapshot")}>
                  <Camera aria-hidden="true" />
                  {intl.formatMessage(m("vms.machine.snapshot"))}
                </DropdownMenuItem>
              ) : null}
              {may("create") && !r.deletedAt ? (
                <DropdownMenuItem asChild>
                  <Link to="/vms/machines/new" search={{ clone: r.id }}>
                    <Copy aria-hidden="true" />
                    {intl.formatMessage(m("vms.machine.clone"))}
                  </Link>
                </DropdownMenuItem>
              ) : null}
              {may("delete") && !r.deletedAt ? (
                <>
                  <DropdownMenuSeparator />
                  <DropdownMenuItem destructive onSelect={() => run(kind, [r])}>
                    <Trash2 aria-hidden="true" />
                    {intl.formatMessage(m("vms.machine.delete"))}
                  </DropdownMenuItem>
                </>
              ) : null}
            </DropdownMenuContent>
          </DropdownMenu>
        );
      },
    },
  ];
}

function Machines({ kind }: { kind: Kind }) {
  const intl = useIntl();
  const f = useFormat();
  const navigate = useNavigate();
  const allowed = usePermission();
  const search = useSearch({ strict: false }) as { new?: unknown };
  const list = useResourceList(kind);
  const { run, dialog } = useKindActions();
  useShowOnScreen({ kind: kind.name });
  const may = (operation: string) => allowed(`${kind.name}.${operation}`);
  const machines = useMemo(() => (list.data?.items ?? []).map(asMachine), [list.data]);
  const columns = useMemo(
    () => machineColumns(intl, f, kind, allowed, run),
    [intl, f, kind, allowed, run],
  );

  // Commands link to a kind's list with ?new=1 to create one.
  useEffect(() => {
    if (search.new) {
      void navigate({ to: "/vms/machines/new", replace: true });
    }
  }, [search.new, navigate]);

  const create = may("create") ? (
    <Button asChild>
      <Link to="/vms/machines/new">
        <Plus aria-hidden="true" />
        {intl.formatMessage(m("vms.machines.new"))}
      </Link>
    </Button>
  ) : null;
  const bulk = ["start", "stop", "restart", "snapshot"].filter((a) => may(a));
  return (
    <div className="mx-auto flex max-w-6xl flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex min-w-0 flex-col gap-1">
          <h1 className="font-semibold text-2xl">{intl.formatMessage(m("vms.machines.title"))}</h1>
          <p className="max-w-prose text-muted-foreground">
            {intl.formatMessage(m("vms.machines.description"))}
          </p>
        </div>
        <div className="flex flex-wrap gap-2">
          <Button asChild variant="outline">
            <Link to="/vms/isos">
              <Disc3 aria-hidden="true" />
              {intl.formatMessage(m("vms.nav.isos"))}
            </Link>
          </Button>
          <Button asChild variant="outline">
            <Link to="/vms/templates">
              <LayoutTemplate aria-hidden="true" />
              {intl.formatMessage(m("vms.nav.templates"))}
            </Link>
          </Button>
          {allowed("vms.host.read") ? (
            <Button asChild variant="outline">
              <Link to="/vms/host">
                <Cpu aria-hidden="true" />
                {intl.formatMessage(m("vms.nav.host"))}
              </Link>
            </Button>
          ) : null}
          {may("create") ? (
            <Button asChild variant="outline">
              <Link to="/vms/machines/new" search={{ from: "import" }}>
                <Import aria-hidden="true" />
                {intl.formatMessage(m("vms.machines.import"))}
              </Link>
            </Button>
          ) : null}
          {/* With no machines, making one is the empty list's one step. */}
          {list.isError || machines.length > 0 ? create : null}
        </div>
      </header>
      {list.data?.truncated ? (
        <Alert tone="info">{intl.formatMessage(m("vms.machines.truncated"))}</Alert>
      ) : null}
      {list.isError ? (
        <ErrorState
          title={intl.formatMessage(m("vms.machines.failed"))}
          error={list.error}
          onRetry={() => void list.refetch()}
        />
      ) : (
        <DataTable
          id="vms.machines"
          label={intl.formatMessage(m("vms.machines.title"))}
          rows={machines}
          rowKey={(r) => r.id}
          columns={columns}
          loading={list.isPending}
          bulkActions={(selected, clear) => {
            const live = selected.filter((r) => phaseOf(r) !== "deleting");
            return (
              <>
                {bulk.map((action) => (
                  <Button
                    key={action}
                    variant="outline"
                    size="sm"
                    disabled={live.length === 0}
                    onClick={() => run(kind, live, action, clear)}
                  >
                    {intl.formatMessage(
                      action === "snapshot"
                        ? m("vms.machine.snapshot")
                        : powerLabels[action as keyof typeof powerLabels],
                    )}
                  </Button>
                ))}
                {may("delete") ? (
                  <Button
                    variant="outline"
                    size="sm"
                    disabled={live.length === 0}
                    onClick={() => run(kind, live, undefined, clear)}
                  >
                    <Trash2 aria-hidden="true" />
                    {intl.formatMessage(m("vms.machine.delete"))}
                  </Button>
                ) : null}
              </>
            );
          }}
          empty={
            <EmptyState
              icon={MonitorCog}
              title={intl.formatMessage(m("vms.machines.empty"))}
              description={intl.formatMessage(m("vms.machines.emptyHelp"))}
              action={create}
            />
          }
        />
      )}
      {dialog}
    </div>
  );
}

/** /vms and /vms/machines: the machines, with their state and power. */
export default function MachinesScreen() {
  return <VmsScreen>{(kinds) => <Machines kind={kinds.machine} />}</VmsScreen>;
}
