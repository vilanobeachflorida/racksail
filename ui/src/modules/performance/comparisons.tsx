import { Link } from "@tanstack/react-router";
import { GitCompare } from "lucide-react";
import { useIntl } from "react-intl";
import type { Resource } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import { When } from "@/app/screens/resources/values";
import { Alert } from "@/design/components/ui/display";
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
import {
  type ComparisonSpec,
  type ComparisonStatus,
  partsOf,
  paths,
  usePerformanceKinds,
} from "./api";
import { PerformanceMessages } from "./catalog";
import { comparisonTitle, m, messageOr, VerdictBadge } from "./parts";

/** A comparison's settings and status, newest first by when it started. */
function sorted(items: readonly Resource[]) {
  return items
    .filter((r) => !r.deletedAt)
    .map((r) => ({ resource: r, ...partsOf<ComparisonSpec, ComparisonStatus>(r) }))
    .sort((a, b) => (b.resource.createdAt ?? "").localeCompare(a.resource.createdAt ?? ""));
}

/**
 * Every change measured before and after: what changed, who made it, how
 * it compares, and those that measured worse and wait for a decision.
 */
function Comparisons() {
  const intl = useIntl();
  const kinds = usePerformanceKinds();
  const list = useResourceList(kinds.comparison);
  const items = sorted(list.data?.items ?? []);
  const waiting = items.filter((c) => c.status.waiting && !c.spec.rolledBack && !c.spec.kept);
  return (
    <div className="mx-auto flex max-w-5xl flex-col gap-6">
      <header className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">
          {intl.formatMessage(m("performance.comparisons.title"))}
        </h1>
        <p className="text-muted-foreground">
          {intl.formatMessage(m("performance.comparisons.description"))}
        </p>
      </header>
      {kinds.isPending || list.isPending ? (
        <Skeleton className="h-64 w-full" />
      ) : list.isError ? (
        <ErrorState
          title={intl.formatMessage(m("performance.comparisons.loadFailed"))}
          error={list.error}
          onRetry={() => void list.refetch()}
        />
      ) : items.length === 0 ? (
        <EmptyState
          icon={GitCompare}
          title={intl.formatMessage(m("performance.comparisons.none"))}
          description={intl.formatMessage(m("performance.comparisons.noneHelp"))}
        />
      ) : (
        <>
          {waiting.length > 0 ? (
            <Alert
              tone="warning"
              title={intl.formatMessage(m("performance.comparisons.waiting"), {
                count: waiting.length,
              })}
            >
              <ul className="flex flex-col gap-1">
                {waiting.map((c) => (
                  <li key={c.resource.id}>
                    <Link to={paths.comparison(c.resource.id)} className="hover:underline">
                      {comparisonTitle(intl, c.spec)}
                    </Link>
                  </li>
                ))}
              </ul>
            </Alert>
          ) : null}
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{intl.formatMessage(m("performance.comparisons.what"))}</TableHead>
                <TableHead>{intl.formatMessage(m("performance.comparisons.source"))}</TableHead>
                <TableHead>{intl.formatMessage(m("performance.comparisons.started"))}</TableHead>
                <TableHead>{intl.formatMessage(m("performance.comparisons.verdict"))}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {items.map((c) => (
                <TableRow key={c.resource.id}>
                  <TableCell>
                    <Link
                      to={paths.comparison(c.resource.id)}
                      className="font-medium hover:underline"
                    >
                      {comparisonTitle(intl, c.spec)}
                    </Link>
                  </TableCell>
                  <TableCell className="text-muted-foreground">
                    {messageOr(intl, `performance.source.${c.spec.source}`, c.spec.source)}
                  </TableCell>
                  <TableCell className="text-muted-foreground">
                    <When time={c.status.started ?? c.resource.createdAt} />
                  </TableCell>
                  <TableCell>
                    <VerdictBadge
                      {...(c.status.verdict ? { verdict: c.status.verdict } : {})}
                      rolledBack={Boolean(c.spec.rolledBack)}
                    />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </>
      )}
    </div>
  );
}

export default function PerformanceComparisons() {
  return (
    <PerformanceMessages>
      <Comparisons />
    </PerformanceMessages>
  );
}
