import { LineChart } from "lucide-react";
import { useIntl } from "react-intl";
import { Sparkline } from "@/design/components/charts/sparkline";
import type { Card } from "./api";
import { m } from "./ids";

interface Series {
  name: string;
  points: { t: string; v: number }[];
}

/** A chart card: a small line for each series a tool answered with, and its latest value. */
export default function ChartCard({ card }: { card: Card }) {
  const intl = useIntl();
  const series = ((card.data as { series?: Series[] } | undefined)?.series ?? []).filter(
    (s) => s.points.length > 0,
  );
  return (
    <div className="flex flex-col gap-2 rounded-md border border-border bg-background p-3 text-sm">
      <div className="flex items-center gap-2">
        <LineChart className="size-4 text-muted-foreground" aria-hidden="true" />
        <span className="font-medium">{card.title}</span>
      </div>
      {series.map((s, n) => {
        const last = s.points[s.points.length - 1];
        const values = s.points.map((p) => p.v);
        const label = intl.formatMessage(m("ai.chart.series"), {
          name: s.name,
          value: intl.formatNumber(last?.v ?? 0, { maximumFractionDigits: 2 }),
        });
        return (
          <div key={s.name} className="flex flex-col gap-1">
            <div className="flex justify-between gap-2 text-xs">
              <span className="font-mono">{s.name}</span>
              <span className="text-muted-foreground">
                {intl.formatMessage(m("ai.chart.range"), {
                  min: intl.formatNumber(Math.min(...values), { maximumFractionDigits: 2 }),
                  max: intl.formatNumber(Math.max(...values), { maximumFractionDigits: 2 }),
                })}
              </span>
            </div>
            <Sparkline values={values} series={n} label={label} height={36} />
          </div>
        );
      })}
    </div>
  );
}
