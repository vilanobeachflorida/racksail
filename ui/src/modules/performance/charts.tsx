import { useMemo } from "react";
import { useIntl } from "react-intl";
import { type ChartEvent, TimeSeries } from "@/design/components/charts/time-series";
import { useFormat } from "@/lib/format";
import type { MetricInfo, TargetPerformance } from "./api";
import { formatMetric, metricName } from "./parts";

// One empty list for a target without measurements, so the memos below
// keep their values across renders.
const noPoints: NonNullable<TargetPerformance["points"]> = [];

/**
 * A chart of some of a site's or a server's measurements over time. One
 * chart has one axis, so it shows those of the first one's unit.
 */
export function MetricChart({
  title,
  data,
  metrics,
  events,
  height,
}: {
  title: string;
  data: TargetPerformance;
  /** The measurements to draw, by name; the same list on every render. */
  metrics: readonly string[];
  events?: readonly ChartEvent[];
  height?: number;
}) {
  const intl = useIntl();
  const format = useFormat();
  const points = data.points ?? noPoints;
  const infos = useMemo(() => {
    const known = data.metrics ?? [];
    const found = metrics
      .map((name) => known.find((i) => i.name === name))
      .filter((i): i is MetricInfo => i !== undefined);
    return found.filter((i) => i.unit === found[0]?.unit);
  }, [data.metrics, metrics]);
  const times = useMemo(() => points.map((p) => new Date(p.at).getTime()), [points]);
  const series = useMemo(
    () =>
      infos.map((info, index) => ({
        label: metricName(intl, info.name),
        values: points.map((p) => p.values[info.name] ?? null),
        color: index,
      })),
    [infos, points, intl],
  );
  const unit = infos[0]?.unit;
  if (!unit || points.length < 2) {
    return null;
  }
  return (
    <TimeSeries
      title={title}
      times={times}
      series={series}
      format={(v) => formatMetric(intl, format, unit, v)}
      {...(events ? { events } : {})}
      {...(height ? { height } : {})}
    />
  );
}
