import { Link } from "@tanstack/react-router";
import { History } from "lucide-react";
import { useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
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
import { useFormat } from "@/lib/format";
import { paths, type RunState, useRunPages } from "../api";
import { BackLink, Gate, m, RunStateBadge, withScreenMessages } from "../parts";

const states: readonly RunState[] = [
  "waiting",
  "running",
  "queued",
  "failed",
  "succeeded",
  "canceled",
  "rejected",
  "skipped",
];

/** The runs of every workflow the person may read, newest first, with what they wait for. */
function Runs() {
  const intl = useIntl();
  const format = useFormat();
  const [state, setState] = useState<RunState | "all">("all");
  const runs = useRunPages({ limit: 100, ...(state === "all" ? {} : { state }) });
  const rows = useMemo(() => (runs.data?.pages ?? []).flatMap((p) => p.runs ?? []), [runs.data]);
  return (
    <Gate pending={false} error={null} failed={intl.formatMessage(m("automations.runs.failed"))}>
      <div className="mx-auto flex max-w-5xl flex-col gap-6">
        <header className="flex flex-col gap-3">
          <BackLink to={paths.workflows}>{intl.formatMessage(m("automations.back"))}</BackLink>
          <div className="flex flex-wrap items-end justify-between gap-4">
            <div className="flex flex-col gap-1">
              <h1 className="font-semibold text-2xl">
                {intl.formatMessage(m("automations.runs.title"))}
              </h1>
              <p className="text-muted-foreground">
                {intl.formatMessage(m("automations.runs.description"))}
              </p>
            </div>
            <Select value={state} onValueChange={(v) => setState(v as RunState | "all")}>
              <SelectTrigger
                className="w-48"
                aria-label={intl.formatMessage(m("automations.runs.filter"))}
              >
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">{intl.formatMessage(m("automations.runs.all"))}</SelectItem>
                {states.map((s) => (
                  <SelectItem key={s} value={s}>
                    {intl.formatMessage(m("automations.run.state"), { state: s })}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
        </header>
        {runs.isPending ? (
          <Skeleton className="h-48 w-full" />
        ) : runs.isError ? (
          <ErrorState
            title={intl.formatMessage(m("automations.runs.failed"))}
            error={runs.error}
            onRetry={() => void runs.refetch()}
          />
        ) : rows.length === 0 ? (
          <EmptyState
            icon={History}
            title={intl.formatMessage(m("automations.runs.empty"))}
            description={intl.formatMessage(m("automations.runs.emptyHelp"))}
          />
        ) : (
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{intl.formatMessage(m("automations.runs.workflow"))}</TableHead>
                <TableHead>{intl.formatMessage(m("automations.runs.state"))}</TableHead>
                <TableHead>{intl.formatMessage(m("automations.runs.trigger"))}</TableHead>
                <TableHead>{intl.formatMessage(m("automations.runs.started"))}</TableHead>
                <TableHead>{intl.formatMessage(m("automations.runs.step"))}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((r) => (
                <TableRow key={r.id}>
                  <TableCell>
                    <Link
                      to={paths.run(r.workflow, r.id)}
                      className="font-medium text-primary underline-offset-4 hover:underline"
                    >
                      {r.workflowName}
                    </Link>
                  </TableCell>
                  <TableCell>
                    <RunStateBadge state={r.state} dryRun={r.dryRun ?? false} />
                  </TableCell>
                  <TableCell>
                    {intl.formatMessage(m("automations.trigger.type"), { type: r.trigger.type })}
                  </TableCell>
                  <TableCell>{format.dateTime(new Date(r.queued))}</TableCell>
                  <TableCell>
                    <span className="font-mono text-xs">{r.step ?? ""}</span>
                    {r.error ? (
                      <span className="block max-w-xs truncate text-danger text-xs">{r.error}</span>
                    ) : null}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
        {runs.hasNextPage ? (
          <Button
            variant="outline"
            className="self-center"
            busy={runs.isFetchingNextPage}
            onClick={() => void runs.fetchNextPage()}
          >
            {intl.formatMessage(m("automations.runs.more"))}
          </Button>
        ) : null}
      </div>
    </Gate>
  );
}

export default withScreenMessages(Runs);
