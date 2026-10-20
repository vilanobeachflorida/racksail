import type { ReactNode } from "react";
import { Sparkline } from "@/design/components/charts/sparkline";

// The charts' code loads with the screens that show measurements, never
// with the home screen's card, which shares the module's other parts.

/**
 * One measurement of a site: its label, the value now, a line under it
 * such as its limit, and how it went lately as a sparkline.
 */
export function Meter({
  label,
  value,
  detail,
  values,
  series = 0,
  chartLabel,
}: {
  label: ReactNode;
  value: ReactNode;
  detail?: ReactNode;
  values?: readonly (number | null)[];
  series?: number;
  chartLabel?: string;
}) {
  return (
    <div className="flex min-w-0 flex-col gap-1 rounded-lg border border-border bg-card p-4">
      <dt className="text-muted-foreground text-xs">{label}</dt>
      <dd className="flex min-w-0 flex-col gap-1">
        <span className="font-semibold text-lg tabular-nums">{value}</span>
        {detail ? <span className="text-muted-foreground text-xs">{detail}</span> : null}
        {values && values.length > 1 && chartLabel ? (
          <Sparkline values={values} series={series} height={28} label={chartLabel} />
        ) : null}
      </dd>
    </div>
  );
}
