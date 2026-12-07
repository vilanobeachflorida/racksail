import { Link, useParams } from "@tanstack/react-router";
import { GitCompare, Undo2 } from "lucide-react";
import { useMemo } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { runAction } from "@/app/screens/resources/api";
import { useKinds } from "@/app/screens/resources/kinds";
import { isMissing, useResource } from "@/app/screens/resources/queries";
import { ResourceLink, When } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { Alert, Progress } from "@/design/components/ui/display";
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
import {
  type ComparisonSpec,
  type ComparisonStatus,
  type MetricResult,
  partsOf,
  paths,
  usePerformanceKinds,
  useTarget,
} from "./api";
import { PerformanceMessages } from "./catalog";
import { MetricChart } from "./charts";
import {
  comparisonTitle,
  formatMetric,
  m,
  messageOr,
  metricName,
  targetPath,
  useChange,
  VerdictBadge,
} from "./parts";

/** How many hours of measurements show the change: its window before it and everything since. */
function hoursFor(spec: ComparisonSpec, status: ComparisonStatus, now: number): number {
  const started = status.started ? new Date(status.started).getTime() : now;
  const window = (spec.windowMinutes || 60) * 60_000;
  return Math.min(336, Math.max(1, Math.ceil((now - started + window) / 3_600_000) + 1));
}

/**
 * One change measured before and after: what it changed, how each
 * measurement moved, the measurements around it, and rolling it back or
 * keeping it.
 */
function Comparison() {
  const intl = useIntl();
  const { comparisonId } = useParams({ strict: false }) as { comparisonId?: string };
  const kinds = usePerformanceKinds();
  const comparison = useResource(kinds.comparison, comparisonId);
  if (kinds.isPending || comparison.isPending) {
    return <Skeleton className="h-64 w-full" />;
  }
  if (comparison.isError || !comparison.data) {
    return isMissing(comparison.error) ? (
      <EmptyState
        headingLevel={1}
        icon={GitCompare}
        title={intl.formatMessage(m("performance.comparison.missing"))}
        action={
          <Button asChild variant="outline">
            <Link activeOptions={{ exact: true }} to={paths.comparisons}>
              {intl.formatMessage(m("performance.comparison.back"))}
            </Link>
          </Button>
        }
      />
    ) : (
      <ErrorState
        title={intl.formatMessage(m("performance.comparison.loadFailed"))}
        error={comparison.error}
        onRetry={() => void comparison.refetch()}
        headingLevel={1}
      />
    );
  }
  const { spec, status } = partsOf<ComparisonSpec, ComparisonStatus>(comparison.data);
  return <ComparisonView id={comparison.data.id} spec={spec} status={status} />;
}

function ComparisonView({
  id,
  spec,
  status,
}: {
  id: string;
  spec: ComparisonSpec;
  status: ComparisonStatus;
}) {
  const intl = useIntl();
  const api = useApi();
  const format = useFormat();
  const allowed = usePermission();
  const kinds = usePerformanceKinds();
  const allKinds = useKinds();
  const change = useChange();
  // The hours are worked out once, so the chart's query keeps its key.
  const hours = useMemo(() => hoursFor(spec, status, Date.now()), [spec, status]);
  const target = useTarget(spec.target, hours);
  const metrics = spec.metrics ?? [];
  const events = useMemo(
    () =>
      status.started
        ? [
            {
              time: new Date(status.started),
              label: intl.formatMessage(m("performance.comparison.changed")),
            },
          ]
        : [],
    [status.started, intl],
  );
  const rolledBack = Boolean(spec.rolledBack);
  const measuring = !status.decided && !rolledBack;
  const started = status.started ? new Date(status.started).getTime() : undefined;
  const ends = status.ends ? new Date(status.ends).getTime() : undefined;
  const elapsed =
    started && ends && ends > started
      ? Math.round(((Date.now() - started) / (ends - started)) * 100)
      : undefined;
  const kind = kinds.comparison;
  const act = (action: "roll_back" | "keep") => {
    if (!kind) {
      return;
    }
    change.start(
      intl.formatMessage(
        m(
          action === "keep"
            ? "performance.comparison.keepTitle"
            : "performance.comparison.rollBackTitle",
        ),
        {
          title: comparisonTitle(intl, spec),
        },
      ),
      intl.formatMessage(
        m(
          action === "keep"
            ? "performance.comparison.keepHelp"
            : "performance.comparison.rollBackHelp",
        ),
      ),
      {
        send: (options) =>
          runAction(api, kind, id, action, action === "keep" ? undefined : {}, options),
      },
    );
  };
  return (
    <div className="mx-auto flex max-w-5xl flex-col gap-6">
      <header className="flex flex-col gap-2">
        <div className="flex flex-wrap items-start justify-between gap-3">
          <h1 className="min-w-0 font-semibold text-2xl">{comparisonTitle(intl, spec)}</h1>
          <VerdictBadge
            {...(status.verdict ? { verdict: status.verdict } : {})}
            rolledBack={rolledBack}
          />
        </div>
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("performance.comparison.made"), {
            source: messageOr(intl, `performance.source.${spec.source}`, spec.source),
            target: target.data ? target.data.name : spec.target,
          })}
          {target.data ? (
            <>
              {" "}
              <Link
                to={targetPath(target.data.kind, target.data.target)}
                className="text-primary hover:underline"
              >
                {intl.formatMessage(m("performance.comparison.openTarget"))}
              </Link>
            </>
          ) : null}
        </p>
      </header>

      {status.waiting && !rolledBack && !spec.kept ? (
        <Alert tone="warning" title={intl.formatMessage(m("performance.comparison.waiting"))}>
          {intl.formatMessage(m("performance.comparison.waitingHelp"))}
        </Alert>
      ) : null}
      {rolledBack ? (
        <Alert tone="info" title={intl.formatMessage(m("performance.comparison.rolledBack"))}>
          {status.rolledBackAt ? (
            <p>
              {intl.formatMessage(m("performance.comparison.rolledBackBy"), {
                who: status.rolledBackBy || "Racksail",
                when: format.relative(new Date(status.rolledBackAt)),
              })}
            </p>
          ) : null}
          {spec.rolledBack?.reason ? <p>{spec.rolledBack.reason}</p> : null}
        </Alert>
      ) : null}
      {measuring && ends ? (
        <section aria-labelledby="comparison-measuring" className="flex flex-col gap-2">
          <p id="comparison-measuring" className="text-sm">
            {intl.formatMessage(m("performance.comparison.measuring"), {
              ends: format.relative(new Date(ends)),
              window: spec.windowMinutes || 60,
            })}
          </p>
          {elapsed !== undefined ? (
            <Progress
              value={Math.min(100, Math.max(0, elapsed))}
              aria-labelledby="comparison-measuring"
            />
          ) : null}
        </section>
      ) : null}

      {(allowed("performance.comparison.roll_back") && !rolledBack) ||
      (allowed("performance.comparison.keep") &&
        status.verdict === "worse" &&
        !spec.kept &&
        !rolledBack) ? (
        <div className="flex flex-wrap gap-2">
          {allowed("performance.comparison.roll_back") && !rolledBack ? (
            <Button
              aria-haspopup="dialog"
              variant={status.verdict === "worse" ? "default" : "outline"}
              onClick={() => act("roll_back")}
            >
              <Undo2 aria-hidden="true" />
              {intl.formatMessage(m("performance.comparison.rollBack"))}
            </Button>
          ) : null}
          {allowed("performance.comparison.keep") &&
          status.verdict === "worse" &&
          !spec.kept &&
          !rolledBack ? (
            <Button aria-haspopup="dialog" variant="outline" onClick={() => act("keep")}>
              {intl.formatMessage(m("performance.comparison.keep"))}
            </Button>
          ) : null}
        </div>
      ) : null}

      <section aria-labelledby="comparison-results" className="flex flex-col gap-3">
        <h2 id="comparison-results" className="font-semibold text-lg">
          {intl.formatMessage(m("performance.comparison.results"))}
        </h2>
        {(status.results ?? []).length === 0 ? (
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("performance.comparison.noResults"))}
          </p>
        ) : (
          <Results results={status.results ?? []} />
        )}
        {target.data
          ? metrics.map((metric) => (
              <MetricChart
                key={metric}
                title={metricName(intl, metric)}
                data={target.data}
                metrics={[metric]}
                events={events}
                height={180}
              />
            ))
          : null}
      </section>

      {(spec.changes ?? []).length > 0 ? (
        <section aria-labelledby="comparison-changes" className="flex flex-col gap-2">
          <h2 id="comparison-changes" className="font-semibold text-lg">
            {intl.formatMessage(m("performance.comparison.changes"))}
          </h2>
          <ul className="flex flex-col gap-1 text-sm">
            {(spec.changes ?? []).map((c) => (
              <li key={c.path}>
                <code translate="no" className="font-mono text-xs">
                  {intl.formatMessage(m("performance.suggestion.change"), {
                    path: c.path,
                    before: c.before === undefined ? format.none : JSON.stringify(c.before),
                    after: c.after === undefined ? format.none : JSON.stringify(c.after),
                  })}
                </code>
              </li>
            ))}
          </ul>
        </section>
      ) : null}

      {(spec.resources ?? []).length > 0 ? (
        <section aria-labelledby="comparison-resources" className="flex flex-col gap-2">
          <h2 id="comparison-resources" className="font-semibold text-lg">
            {intl.formatMessage(m("performance.comparison.resources"))}
          </h2>
          <ul className="flex flex-col gap-1">
            {(spec.resources ?? []).map((r) => (
              <li key={r}>
                <ResourceLink id={r} kinds={allKinds.data ?? []} />
              </li>
            ))}
          </ul>
        </section>
      ) : null}

      {status.started ? (
        <p className="text-muted-foreground text-xs">
          {intl.formatMessage(m("performance.comparison.started"), {
            when: <When key="when" time={status.started} />,
          })}
        </p>
      ) : null}
      {change.dialog}
    </div>
  );
}

/** How each measurement moved, before against after. */
function Results({ results }: { results: readonly MetricResult[] }) {
  const intl = useIntl();
  const format = useFormat();
  return (
    <Table>
      <TableHeader>
        <TableRow>
          <TableHead>{intl.formatMessage(m("performance.comparison.metric"))}</TableHead>
          <TableHead className="text-end">
            {intl.formatMessage(m("performance.comparison.before"))}
          </TableHead>
          <TableHead className="text-end">
            {intl.formatMessage(m("performance.comparison.after"))}
          </TableHead>
          <TableHead className="text-end">
            {intl.formatMessage(m("performance.comparison.change"))}
          </TableHead>
          <TableHead>{intl.formatMessage(m("performance.comparison.outcome"))}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {results.map((r) => {
          const unit = r.unit ?? "count";
          return (
            <TableRow key={r.metric}>
              <TableCell>{metricName(intl, r.metric)}</TableCell>
              <TableCell className="text-end tabular-nums">
                {r.before.samples > 0
                  ? formatMetric(intl, format, unit, r.before.value)
                  : format.none}
              </TableCell>
              <TableCell className="text-end tabular-nums">
                {r.after.samples > 0
                  ? formatMetric(intl, format, unit, r.after.value)
                  : format.none}
              </TableCell>
              <TableCell className="text-end tabular-nums">
                {r.outcome === "unknown"
                  ? format.none
                  : intl.formatNumber(r.changePercent / 100, {
                      style: "percent",
                      signDisplay: "exceptZero",
                      maximumFractionDigits: 1,
                    })}
              </TableCell>
              <TableCell>
                {intl.formatMessage(m("performance.outcome"), { outcome: r.outcome })}
              </TableCell>
            </TableRow>
          );
        })}
      </TableBody>
    </Table>
  );
}

export default function PerformanceComparison() {
  return (
    <PerformanceMessages>
      <Comparison />
    </PerformanceMessages>
  );
}
