import { Gauge } from "lucide-react";
import { useIntl } from "react-intl";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import { useLiveQuery } from "@/lib/live";
import type { ResourceContext } from "@/modules/types";
import { containersKey, getStats, statsStreamURL, workloadOf } from "./api";
import { messages as m } from "./messages";
import type { ContainerUse } from "./model";

/**
 * What each running container of an app or a stack uses now, as the panel
 * streams it, measured again every few seconds.
 */
export default function UsageTab({ kind, resource }: ResourceContext) {
  const intl = useIntl();
  const api = useApi();
  const format = useFormat();
  const workload = workloadOf(kind);
  const stats = useLiveQuery<ContainerUse[], { containers?: ContainerUse[] | null }>({
    queryKey: [...containersKey, "stats", resource.id],
    queryFn: () => getStats(api, workload, resource.id),
    stream: { url: statsStreamURL(workload, resource.id), types: ["stats"] },
    apply: (current, event) => event.data?.containers ?? current ?? [],
  });
  if (stats.isPending) {
    return <Skeleton className="h-32 w-full" />;
  }
  if (stats.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m.usageFailed)}
        error={stats.error}
        onRetry={() => void stats.refetch()}
      />
    );
  }
  if (stats.data.length === 0) {
    return (
      <EmptyState
        icon={Gauge}
        title={intl.formatMessage(m.usageNone)}
        description={intl.formatMessage(m.usageNoneHelp)}
      />
    );
  }
  return (
    <Table aria-label={intl.formatMessage(m.usageTitle)}>
      <TableHeader>
        <TableRow>
          <TableHead>{intl.formatMessage(m.colContainer)}</TableHead>
          <TableHead>{intl.formatMessage(m.colCPU)}</TableHead>
          <TableHead>{intl.formatMessage(m.colMemory)}</TableHead>
          <TableHead>{intl.formatMessage(m.colNetwork)}</TableHead>
          <TableHead>{intl.formatMessage(m.colDisk)}</TableHead>
          <TableHead>{intl.formatMessage(m.colProcesses)}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {stats.data.map((c) => (
          <TableRow key={c.container}>
            <TableCell className="font-medium" translate="no">
              {c.service || c.container}
            </TableCell>
            <TableCell>
              {intl.formatMessage(m.usageCPU, {
                percent: format.percent(c.stats.cpuPercent / 100),
              })}
            </TableCell>
            <TableCell>
              {c.stats.memoryLimitBytes
                ? intl.formatMessage(m.usageMemory, {
                    used: format.bytes(c.stats.memoryBytes, { binary: true }),
                    limit: format.bytes(c.stats.memoryLimitBytes, { binary: true }),
                  })
                : format.bytes(c.stats.memoryBytes, { binary: true })}
            </TableCell>
            <TableCell>
              {intl.formatMessage(m.usageNetwork, {
                received: format.bytes(c.stats.netRxBytes),
                sent: format.bytes(c.stats.netTxBytes),
              })}
            </TableCell>
            <TableCell>
              {intl.formatMessage(m.usageDisk, {
                read: format.bytes(c.stats.blockReadBytes),
                written: format.bytes(c.stats.blockWriteBytes),
              })}
            </TableCell>
            <TableCell>{format.number(c.stats.pids)}</TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}
