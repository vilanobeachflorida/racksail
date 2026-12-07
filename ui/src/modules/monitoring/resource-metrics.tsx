import { LineChart } from "lucide-react";
import { useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import type { ResourceContext } from "@/modules/types";
import { type Range, type SeriesInfo, useMonitoringPulse, useSeries } from "./api";
import { MonitoringMessages } from "./catalog";
import { m } from "./ids";
import { checkTarget, metricGroups } from "./metrics";
import { RangePicker, Section } from "./parts";
import { GroupCharts } from "./target-charts";

const loading = <Skeleton className="h-64 w-full" />;

/**
 * The metrics tab of what runs, such as an account, a site, an app or a
 * VM, and of a check: charts of everything recorded about it.
 */
export default function ResourceMetricsTab(props: ResourceContext) {
  return (
    <MonitoringMessages optional fallback={loading}>
      <ResourceMetrics {...props} />
    </MonitoringMessages>
  );
}

/**
 * What a resource's series are about, its own first: what runs for it,
 * its requests and modules' metrics are about its ID, and each of the
 * health checks of what runs for it about the check.
 */
export function resourceTargets(series: readonly SeriesInfo[], id: string): string[] {
  const targets = [...new Set(series.map((s) => s.target ?? ""))];
  return targets.sort((a, b) => (a === id ? -1 : b === id ? 1 : a.localeCompare(b)));
}

function ResourceMetrics({ resource }: ResourceContext) {
  const intl = useIntl();
  useMonitoringPulse();
  const [range, setRange] = useState<Range>("24h");
  const series = useSeries({ resource: resource.id });
  const targets = useMemo(
    () => resourceTargets(series.data ?? [], resource.id),
    [series.data, resource.id],
  );
  if (series.error) {
    return (
      <ErrorState
        title={intl.formatMessage(m("monitoring.resourceMetrics.failed"))}
        error={series.error}
        onRetry={() => void series.refetch()}
      />
    );
  }
  if (series.isPending) {
    return loading;
  }
  if (targets.length === 0) {
    return (
      <EmptyState
        icon={LineChart}
        title={intl.formatMessage(m("monitoring.resourceMetrics.empty"))}
        description={intl.formatMessage(m("monitoring.resourceMetrics.emptyHelp"))}
      />
    );
  }
  return (
    <div className="flex flex-col gap-6">
      <div className="flex justify-end">
        <RangePicker value={range} onChange={setRange} />
      </div>
      {targets.map((target) => {
        const groups = metricGroups(series.data ?? [], target);
        if (target === resource.id) {
          return <GroupCharts key={target} target={target} groups={groups} range={range} />;
        }
        return (
          <Section
            key={target}
            title={intl.formatMessage(m("monitoring.resourceMetrics.check"), {
              name: checkTarget(target).check ?? target,
            })}
          >
            <GroupCharts target={target} groups={groups} range={range} />
          </Section>
        );
      })}
    </div>
  );
}
