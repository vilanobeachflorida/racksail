import { Link } from "@tanstack/react-router";
import { MonitorCog } from "lucide-react";
import { useIntl } from "react-intl";
import { useResourceList } from "@/app/screens/resources/queries";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useFormat } from "@/lib/format";
import type { ResourceContext } from "@/modules/types";
import { asMachine, list, machinePath, useVmsKinds } from "../api";
import { VmsMessages } from "../i18n";
import { m } from "../m";
import { MachineState, TypeBadge } from "../shared";

/** A storage pool's Machines tab: the machines whose disks are on it. */
export default function PoolMachinesTab({ resource }: ResourceContext) {
  return (
    <VmsMessages fallback={<Skeleton className="h-32 w-full" />}>
      <PoolMachines poolId={resource.id} />
    </VmsMessages>
  );
}

function PoolMachines({ poolId }: { poolId: string }) {
  const intl = useIntl();
  const f = useFormat();
  const kinds = useVmsKinds();
  const machines = useResourceList(kinds.machine, { storagePool: poolId });
  if (kinds.pending || machines.isPending) {
    return <Skeleton className="h-32 w-full" />;
  }
  if (machines.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("vms.tabs.poolFailed"))}
        error={machines.error}
        onRetry={() => void machines.refetch()}
      />
    );
  }
  const items = (machines.data?.items ?? []).map(asMachine);
  if (items.length === 0) {
    return (
      <EmptyState
        icon={MonitorCog}
        title={intl.formatMessage(m("vms.tabs.poolEmpty"))}
        description={intl.formatMessage(m("vms.tabs.poolEmptyHelp"))}
      />
    );
  }
  return (
    <Table>
      <TableCaption className="sr-only">
        {intl.formatMessage(m("vms.tabs.poolMachines"))}
      </TableCaption>
      <TableHeader>
        <TableRow>
          <TableHead>{intl.formatMessage(m("vms.machines.name"))}</TableHead>
          <TableHead>{intl.formatMessage(m("vms.machines.kind"))}</TableHead>
          <TableHead>{intl.formatMessage(m("vms.machines.state"))}</TableHead>
          <TableHead>{intl.formatMessage(m("vms.tabs.disks"))}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {items.map((x) => (
          <TableRow key={x.id}>
            <TableCell>
              <Link
                to={machinePath(x.id)}
                className="font-medium hover:underline focus-visible:focus-ring"
              >
                {x.spec.name}
              </Link>
            </TableCell>
            <TableCell>
              <TypeBadge type={x.spec.type} />
            </TableCell>
            <TableCell>
              <MachineState machine={x} />
            </TableCell>
            <TableCell className="tabular-nums">
              {f.bytes(list(x.spec.disks).reduce((sum, d) => sum + d.sizeGB, 0) * 1073741824, {
                binary: true,
              })}
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}
