import { useCallback } from "react";
import { useIntl } from "react-intl";
import { Card, CardContent } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { type Range, useChart } from "./api";
import { m } from "./ids";
import { groupTitle, type MetricGroup, seriesLabel } from "./metrics";
import { MetricChart } from "./parts";

/** The words a series goes by on a chart, from its metric and labels. */
export function useSeriesLabels(): (
  name: string,
  target?: string,
  labels?: Record<string, string>,
) => string {
  const intl = useIntl();
  return useCallback(
    (name: string, _target?: string, labels?: Record<string, string>) =>
      seriesLabel(intl, name, labels),
    [intl],
  );
}

/** One chart of a target's metrics over a range, or why it couldn't be drawn. */
export function GroupChart({
  target,
  group,
  range,
}: {
  /** What the series are about; the server when empty. */
  target: string;
  group: MetricGroup;
  range: Range;
}) {
  const intl = useIntl();
  const labels = useSeriesLabels();
  const chart = useChart(group.names, range, target || undefined);
  const title = groupTitle(intl, group);
  if (chart.error) {
    return (
      <ErrorState
        title={intl.formatMessage(m("monitoring.chart.failed"), { title })}
        error={chart.error}
        onRetry={() => void chart.refetch()}
      />
    );
  }
  if (chart.isPending) {
    return <Skeleton className="h-56 w-full" />;
  }
  return <MetricChart title={title} chart={chart.data} labels={labels} />;
}

/** Charts of a target's metrics, two side by side on wide screens. */
export function GroupCharts({
  target,
  groups,
  range,
}: {
  target: string;
  groups: readonly MetricGroup[];
  range: Range;
}) {
  return (
    <div className="grid gap-4 lg:grid-cols-2">
      {groups.map((g) => (
        <Card key={g.id}>
          <CardContent className="pt-4">
            <GroupChart target={target} group={g} range={range} />
          </CardContent>
        </Card>
      ))}
    </div>
  );
}
