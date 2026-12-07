import { Link, useParams } from "@tanstack/react-router";
import { Activity, Play } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { runAction } from "@/app/screens/resources/api";
import { resourcePath } from "@/app/screens/resources/kinds";
import { isMissing, useResource } from "@/app/screens/resources/queries";
import { When } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState, StatTile } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useApi } from "@/lib/api/context";
import { codedText } from "@/lib/coded";
import { useFormat } from "@/lib/format";
import {
  type CapacityTestSpec,
  type CapacityTestStatus,
  type LoadStep,
  partsOf,
  paths,
  usePerformanceKinds,
  useSites,
} from "./api";
import { PerformanceMessages } from "./catalog";
import { formatMs, m, useChange } from "./parts";

/** One capacity test: what it loads, what its last run found step by step, and running it. */
function CapacityTest() {
  const intl = useIntl();
  const api = useApi();
  const format = useFormat();
  const allowed = usePermission();
  const { testId } = useParams({ strict: false }) as { testId?: string };
  const kinds = usePerformanceKinds();
  const test = useResource(kinds.capacityTest, testId);
  const sites = useSites();
  const change = useChange();
  if (kinds.isPending || test.isPending) {
    return <Skeleton className="h-64 w-full" />;
  }
  if (test.isError || !test.data) {
    return isMissing(test.error) ? (
      <EmptyState
        headingLevel={1}
        icon={Activity}
        title={intl.formatMessage(m("performance.capacityTest.missing"))}
        action={
          <Button asChild variant="outline">
            <Link activeOptions={{ exact: true }} to={paths.capacity}>
              {intl.formatMessage(m("performance.capacityTest.back"))}
            </Link>
          </Button>
        }
      />
    ) : (
      <ErrorState
        title={intl.formatMessage(m("performance.capacityTest.loadFailed"))}
        error={test.error}
        onRetry={() => void test.refetch()}
        headingLevel={1}
      />
    );
  }
  const resource = test.data;
  const { spec, status } = partsOf<CapacityTestSpec, CapacityTestStatus>(resource);
  const site = sites.sites.find((s) => s.id === spec.site)?.name ?? spec.site;
  const last = status.last;
  const kind = kinds.capacityTest;
  const busy = status.phase === "applying" || status.phase === "pending";
  return (
    <div className="mx-auto flex max-w-5xl flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-3">
        <div className="flex min-w-0 flex-col gap-1">
          <h1 className="font-semibold text-2xl">
            {intl.formatMessage(m("performance.capacityTest.title"), { site })}
          </h1>
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("performance.capacityTest.ramp"), {
              max: spec.maxConcurrency || 50,
              steps: spec.steps || 5,
              seconds: spec.stepSeconds || 15,
              latency: formatMs(intl, spec.latencyMs || 1000),
              errors: spec.errorPercent || 2,
            })}
          </p>
        </div>
        <div className="flex flex-wrap gap-2">
          {allowed("performance.capacity_test.run") && kind ? (
            <Button
              aria-haspopup="dialog"
              busy={busy}
              onClick={() =>
                change.start(
                  intl.formatMessage(m("performance.capacityTest.runTitle"), { site }),
                  intl.formatMessage(m("performance.capacityTest.runHelp")),
                  {
                    send: (options) => runAction(api, kind, resource.id, "run", undefined, options),
                  },
                )
              }
            >
              <Play aria-hidden="true" />
              {intl.formatMessage(m("performance.capacityTest.run"))}
            </Button>
          ) : null}
          {kind ? (
            <Button asChild variant="outline">
              <Link to={resourcePath(kind, resource.id)}>
                {intl.formatMessage(m("performance.capacityTest.settings"))}
              </Link>
            </Button>
          ) : null}
        </div>
      </header>

      {status.phase === "failed" || status.phase === "degraded" ? (
        <Alert tone="danger" title={intl.formatMessage(m("performance.capacityTest.failed"))}>
          {codedText(intl, status)}
        </Alert>
      ) : null}

      {last ? (
        <>
          <section aria-labelledby="capacity-result" className="flex flex-col gap-3">
            <h2 id="capacity-result" className="font-semibold text-lg">
              {intl.formatMessage(m("performance.capacityTest.result"))}
            </h2>
            <div className="grid gap-3 sm:grid-cols-3">
              <StatTile
                label={intl.formatMessage(m("performance.capacityTest.capacity"))}
                value={intl.formatMessage(m("performance.capacity.rps"), {
                  value: format.number(last.capacityRps, { maximumFractionDigits: 1 }),
                })}
              />
              <StatTile
                label={intl.formatMessage(m("performance.capacityTest.concurrency"))}
                value={format.number(last.capacityConcurrency)}
              />
              <StatTile
                label={intl.formatMessage(m("performance.capacityTest.limitedBy"))}
                value={intl.formatMessage(m("performance.capacityTest.limit"), {
                  limit: last.limitedBy,
                })}
              />
            </div>
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("performance.capacityTest.ran"), {
                url: last.url,
                when: <When key="when" time={last.finished} />,
              })}
            </p>
            <Steps steps={last.steps ?? []} best={last.capacityConcurrency} />
          </section>
          {(status.history ?? []).length > 1 ? (
            <section aria-labelledby="capacity-history" className="flex flex-col gap-3">
              <h2 id="capacity-history" className="font-semibold text-lg">
                {intl.formatMessage(m("performance.capacityTest.history"))}
              </h2>
              <Table>
                <TableHeader>
                  <TableRow>
                    <TableHead>{intl.formatMessage(m("performance.capacityTest.when"))}</TableHead>
                    <TableHead className="text-end">
                      {intl.formatMessage(m("performance.capacityTest.capacity"))}
                    </TableHead>
                    <TableHead className="text-end">
                      {intl.formatMessage(m("performance.capacityTest.p95"))}
                    </TableHead>
                    <TableHead>
                      {intl.formatMessage(m("performance.capacityTest.limitedBy"))}
                    </TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {(status.history ?? []).map((h) => (
                    <TableRow key={h.finished}>
                      <TableCell>
                        <When time={h.finished} />
                      </TableCell>
                      <TableCell className="text-end tabular-nums">
                        {intl.formatMessage(m("performance.capacity.rps"), {
                          value: format.number(h.capacityRps, { maximumFractionDigits: 1 }),
                        })}
                      </TableCell>
                      <TableCell className="text-end tabular-nums">
                        {formatMs(intl, h.p95Ms)}
                      </TableCell>
                      <TableCell>
                        {intl.formatMessage(m("performance.capacityTest.limit"), {
                          limit: h.limitedBy,
                        })}
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </section>
          ) : null}
        </>
      ) : (
        <EmptyState
          icon={Activity}
          title={intl.formatMessage(m("performance.capacityTest.notRun"))}
          description={intl.formatMessage(m("performance.capacityTest.notRunHelp"))}
        />
      )}
      {change.dialog}
    </div>
  );
}

/** Each step of a run's ramp, the best one marked. */
function Steps({ steps, best }: { steps: readonly LoadStep[]; best: number }) {
  const intl = useIntl();
  const format = useFormat();
  return (
    <Table>
      <TableHeader>
        <TableRow>
          <TableHead className="text-end">
            {intl.formatMessage(m("performance.capacityTest.inFlight"))}
          </TableHead>
          <TableHead className="text-end">
            {intl.formatMessage(m("performance.capacityTest.answered"))}
          </TableHead>
          <TableHead className="text-end">
            {intl.formatMessage(m("performance.capacityTest.p50"))}
          </TableHead>
          <TableHead className="text-end">
            {intl.formatMessage(m("performance.capacityTest.p95"))}
          </TableHead>
          <TableHead className="text-end">
            {intl.formatMessage(m("performance.capacityTest.p99"))}
          </TableHead>
          <TableHead className="text-end">
            {intl.formatMessage(m("performance.capacityTest.failedShare"))}
          </TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {steps.map((s) => (
          <TableRow key={s.concurrency} aria-current={s.concurrency === best ? "true" : undefined}>
            <TableCell className="text-end tabular-nums">
              {s.concurrency === best
                ? intl.formatMessage(m("performance.capacityTest.best"), {
                    value: format.number(s.concurrency),
                  })
                : format.number(s.concurrency)}
            </TableCell>
            <TableCell className="text-end tabular-nums">
              {intl.formatMessage(m("performance.capacity.rps"), {
                value: format.number(s.rps, { maximumFractionDigits: 1 }),
              })}
            </TableCell>
            <TableCell className="text-end tabular-nums">{formatMs(intl, s.p50Ms)}</TableCell>
            <TableCell className="text-end tabular-nums">{formatMs(intl, s.p95Ms)}</TableCell>
            <TableCell className="text-end tabular-nums">{formatMs(intl, s.p99Ms)}</TableCell>
            <TableCell className="text-end tabular-nums">
              {format.percent(s.errorPercent / 100, 1)}
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}

export default function PerformanceCapacityTest() {
  return (
    <PerformanceMessages>
      <CapacityTest />
    </PerformanceMessages>
  );
}
