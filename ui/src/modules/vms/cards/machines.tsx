import { Link } from "@tanstack/react-router";
import { MonitorCog, Plus } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { useResourceList } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { asMachine, type Machine, machineKind, machinePath, useVmsKinds } from "../api";
import { VmsMessages } from "../i18n";
import { m } from "../m";
import { MachineState } from "../shared";

/** How many machines are shown by name; the rest are counted. */
const shown = 5;

/** The order machines are listed in: those that need a look first, then running ones, by name. */
export function cardOrder(a: Machine, b: Machine): number {
  const rank = (x: Machine) => {
    const state = x.status?.state;
    if (state === "error" || state === "missing" || x.status?.phase === "failed") return 0;
    if (state === "running") return 1;
    if (state === "paused") return 2;
    return 3;
  };
  return rank(a) - rank(b) || a.spec.name.localeCompare(b.spec.name);
}

/** The home screen's card: how many machines run, and the first few with their state. */
export default function MachinesCard() {
  return (
    <VmsMessages fallback={<Skeleton className="h-40 w-full rounded-lg" />}>
      <Machines />
    </VmsMessages>
  );
}

function Machines() {
  const intl = useIntl();
  const allowed = usePermission();
  const kinds = useVmsKinds();
  const list = useResourceList(kinds.machine);
  const machines = (list.data?.items ?? []).map(asMachine).filter((x) => !x.deletedAt);
  const running = machines.filter((x) => x.status?.state === "running").length;
  return (
    <Card aria-labelledby="vms-card" className="h-full">
      <CardHeader className="flex-row items-center justify-between gap-2">
        <CardTitle id="vms-card">
          <Link to="/vms" className="hover:underline focus-visible:focus-ring">
            {intl.formatMessage(m("vms.cards.machines"))}
          </Link>
        </CardTitle>
        {machines.length > 0 ? (
          <span className="text-muted-foreground text-sm">
            {intl.formatMessage(m("vms.cards.running"), { running, count: machines.length })}
          </span>
        ) : null}
      </CardHeader>
      <CardContent>
        {kinds.error || list.isError ? (
          <ErrorState
            title={intl.formatMessage(m("vms.cards.failed"))}
            error={kinds.error ?? list.error}
            onRetry={() => {
              if (kinds.error) {
                kinds.refetch();
              } else {
                void list.refetch();
              }
            }}
          />
        ) : kinds.pending || list.isPending ? (
          <Skeleton className="h-24 w-full" />
        ) : machines.length === 0 ? (
          <div className="flex flex-col items-start gap-3">
            <p className="flex items-center gap-2 text-muted-foreground">
              <MonitorCog className="size-4" aria-hidden="true" />
              {intl.formatMessage(m("vms.cards.none"))}
            </p>
            {allowed(`${machineKind}.create`) ? (
              <Button asChild size="sm" variant="outline">
                <Link to="/vms/machines/new">
                  <Plus aria-hidden="true" />
                  {intl.formatMessage(m("vms.machines.new"))}
                </Link>
              </Button>
            ) : null}
          </div>
        ) : (
          <ul className="flex flex-col divide-y divide-border">
            {[...machines]
              .sort(cardOrder)
              .slice(0, shown)
              .map((x) => (
                <li key={x.id} className="flex items-center justify-between gap-3 py-2">
                  <Link
                    to={machinePath(x.id)}
                    className="truncate font-medium hover:underline focus-visible:focus-ring"
                  >
                    {x.spec.name}
                  </Link>
                  <MachineState machine={x} />
                </li>
              ))}
            {machines.length > shown ? (
              <li className="py-2">
                <Link
                  to="/vms"
                  className="text-primary text-sm underline-offset-4 hover:underline focus-visible:focus-ring"
                >
                  {intl.formatMessage(m("vms.cards.more"), { count: machines.length - shown })}
                </Link>
              </li>
            ) : null}
          </ul>
        )}
      </CardContent>
    </Card>
  );
}
