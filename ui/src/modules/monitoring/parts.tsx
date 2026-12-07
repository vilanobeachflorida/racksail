import { Link } from "@tanstack/react-router";
import { ArrowLeft } from "lucide-react";
import { type ReactNode, useMemo } from "react";
import { type IntlShape, type MessageDescriptor, useIntl } from "react-intl";
import { isOn, useModuleStates } from "@/app/modules";
import { ScreenMessages, ScreenSkeleton } from "@/app/screens/catalog";
import { ModuleOff } from "@/app/screens/resources/layout";
import {
  type ChartEvent,
  TimeSeries,
  type TimeSeriesProps,
} from "@/design/components/charts/time-series";
import { Badge } from "@/design/components/ui/display";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { ErrorState, type Status, StatusDot } from "@/design/components/ui/states";
import { ApiError } from "@/lib/api/client";
import { eventText, type Severity, type TimelineEvent } from "@/lib/events";
import { type Formatters, useFormat } from "@/lib/format";
import { cn } from "@/lib/utils";
import { type Chart, type MetricUnit, type Range, ranges, useMonitoringPulse } from "./api";
import { MonitoringMessages } from "./catalog";
import { m } from "./ids";

/** Where the module's screens are. */
export const base = "/monitoring";

/**
 * A screen of the module, with the panel's screens' words and the
 * module's own, reading what it shows again whenever monitoring records
 * something new.
 */
export function MonitoringScreen({ children }: { children: ReactNode }) {
  return (
    <ScreenMessages>
      <MonitoringMessages>
        <Pulse />
        {children}
      </MonitoringMessages>
    </ScreenMessages>
  );
}

function Pulse() {
  useMonitoringPulse();
  return null;
}

/** A screen's heading, what it is for, and what can be done from it. */
export function ScreenHeader({
  title,
  description,
  actions,
  back,
}: {
  title: ReactNode;
  description?: ReactNode;
  actions?: ReactNode;
  back?: { to: string; label: string };
}) {
  return (
    <div className="flex flex-col gap-3">
      {back ? (
        <Link
          activeOptions={{ exact: true }}
          to={back.to}
          className="inline-flex w-fit items-center gap-1 text-muted-foreground text-sm hover:text-foreground focus-visible:focus-ring"
        >
          <ArrowLeft className="size-4 rtl:rotate-180" aria-hidden="true" />
          {back.label}
        </Link>
      ) : null}
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="flex min-w-0 flex-col gap-1">
          <h1 className="font-semibold text-2xl">{title}</h1>
          {description ? <p className="text-muted-foreground">{description}</p> : null}
        </div>
        {actions ? <div className="flex flex-wrap items-center gap-2">{actions}</div> : null}
      </div>
    </div>
  );
}

/**
 * What a screen shows before its data: the module being off, the data
 * loading, or why it didn't load.
 */
export function Gate({
  pending,
  error,
  failed,
  onRetry,
  children,
}: {
  pending: boolean;
  error: unknown;
  /** What failed to load, in a few words. */
  failed: string;
  onRetry?: () => void;
  children: ReactNode;
}) {
  const states = useModuleStates();
  if (!isOn(states, "monitoring")) {
    return <ModuleOff module="monitoring" />;
  }
  if (error) {
    return (
      <div className="mx-auto max-w-3xl">
        <ErrorState
          title={failed}
          error={error}
          headingLevel={1}
          {...(onRetry ? { onRetry } : {})}
        />
      </div>
    );
  }
  if (pending) {
    return <ScreenSkeleton />;
  }
  return <>{children}</>;
}

/** A section of a screen, with its heading. */
export function Section({
  title,
  description,
  actions,
  children,
  className,
}: {
  title: ReactNode;
  description?: ReactNode;
  actions?: ReactNode;
  children: ReactNode;
  className?: string;
}) {
  return (
    <section className={cn("flex flex-col gap-3", className)}>
      <div className="flex flex-wrap items-end justify-between gap-2">
        <div className="flex flex-col gap-0.5">
          <h2 className="font-semibold text-lg">{title}</h2>
          {description ? <p className="text-muted-foreground text-sm">{description}</p> : null}
        </div>
        {actions ? <div className="flex flex-wrap items-center gap-2">{actions}</div> : null}
      </div>
      {children}
    </section>
  );
}

const rangeMessages: Record<Range, MessageDescriptor> = {
  "1h": m("monitoring.range.1h"),
  "24h": m("monitoring.range.24h"),
  "7d": m("monitoring.range.7d"),
  "30d": m("monitoring.range.30d"),
  "90d": m("monitoring.range.90d"),
};

/** Picks how far back a screen looks. */
export function RangePicker({
  value,
  onChange,
  choices = ranges,
}: {
  value: Range;
  onChange: (range: Range) => void;
  choices?: readonly Range[];
}) {
  const intl = useIntl();
  return (
    <Select value={value} onValueChange={(v) => onChange(v as Range)}>
      <SelectTrigger className="w-44" aria-label={intl.formatMessage(m("monitoring.range.label"))}>
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        {choices.map((r) => (
          <SelectItem key={r} value={r}>
            {intl.formatMessage(rangeMessages[r])}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  );
}

/** How values of a unit read, in the person's language. */
export function formatUnit(
  intl: IntlShape,
  f: Formatters,
  unit: MetricUnit | string,
): (value: number) => string {
  switch (unit) {
    case "percent":
      return (v) => f.percent(v / 100);
    case "bytes":
      return (v) => f.bytes(v);
    case "bytes_per_second":
      return (v) => f.bytes(v, { perSecond: true });
    case "per_second":
      return (v) =>
        intl.formatMessage(m("monitoring.unit.perSecond"), {
          value: intl.formatNumber(v, { maximumFractionDigits: 2 }),
        });
    case "milliseconds":
      return (v) =>
        intl.formatMessage(m("monitoring.unit.milliseconds"), {
          value: intl.formatNumber(v, { maximumFractionDigits: v < 10 ? 1 : 0 }),
        });
    case "seconds":
      return (v) => f.duration(v);
    default:
      return (v) => intl.formatNumber(v, { maximumFractionDigits: 2 });
  }
}

/** A duration in milliseconds, with a decimal under ten. */
export function useMilliseconds(): (value: number) => string {
  const intl = useIntl();
  const f = useFormat();
  return useMemo(() => formatUnit(intl, f, "milliseconds"), [intl, f]);
}

const chartSeverity: Record<Severity, ChartEvent["severity"]> = {
  info: "info",
  notice: "info",
  warning: "warning",
  error: "error",
  critical: "error",
};

/** Events of the timeline, as a chart draws them over its values. */
export function chartEvents(intl: IntlShape, events: readonly TimelineEvent[]): ChartEvent[] {
  return events.map((e) => ({
    time: new Date(e.time).getTime(),
    label: eventText(intl, e),
    severity: chartSeverity[e.severity] ?? "info",
  }));
}

/** A series of a chart, on the times the chart's series share. */
export interface AlignedSeries {
  name: string;
  target?: string;
  labels?: Record<string, string>;
  unit: string;
  values: (number | null)[];
}

/** The series of a chart, put on the times they share. */
export function alignChart(chart: Chart | undefined): {
  times: number[];
  series: AlignedSeries[];
} {
  const all = chart?.series ?? [];
  const times = [...new Set(all.flatMap((s) => (s.points ?? []).map((p) => p.t)))].sort(
    (a, b) => a - b,
  );
  const at = new Map(times.map((t, i) => [t, i]));
  return {
    times,
    series: all.map((s) => {
      const values: (number | null)[] = times.map(() => null);
      for (const p of s.points ?? []) {
        const i = at.get(p.t);
        if (i !== undefined) {
          values[i] = p.avg;
        }
      }
      return {
        name: s.name,
        ...(s.target ? { target: s.target } : {}),
        ...(s.labels && Object.keys(s.labels).length > 0 ? { labels: s.labels } : {}),
        unit: s.unit,
        values,
      };
    }),
  };
}

/**
 * A chart of values over time, or, until there are two of them to draw a
 * line between, a word that it fills in as values are recorded.
 */
export function TimeChart(props: TimeSeriesProps) {
  const intl = useIntl();
  if (props.times.length < 2) {
    return (
      <div className="flex flex-col gap-2">
        <span className="font-medium text-sm">{props.title}</span>
        <p className="py-10 text-center text-muted-foreground text-sm">
          {intl.formatMessage(m("monitoring.chart.filling"))}
        </p>
      </div>
    );
  }
  return <TimeSeries {...props} />;
}

/** A chart of metrics with the event timeline drawn over it. */
export function MetricChart({
  title,
  chart,
  labels,
  events,
  height,
}: {
  title: string;
  chart: Chart | undefined;
  /** The series' names for people, by metric, target and the labels that tell a metric's series apart. */
  labels: (name: string, target?: string, labels?: Record<string, string>) => string;
  events?: readonly ChartEvent[];
  height?: number;
}) {
  const intl = useIntl();
  const f = useFormat();
  const aligned = useMemo(() => alignChart(chart), [chart]);
  const unit = aligned.series[0]?.unit ?? "count";
  const series = useMemo(
    () =>
      aligned.series.map((s) => ({ label: labels(s.name, s.target, s.labels), values: s.values })),
    [aligned, labels],
  );
  return (
    <TimeChart
      title={title}
      times={aligned.times}
      series={series}
      format={formatUnit(intl, f, unit)}
      {...(events ? { events } : {})}
      {...(height ? { height } : {})}
    />
  );
}

const serviceStates: Record<string, { status: Status; message: MessageDescriptor }> = {
  ok: { status: "ok", message: m("monitoring.state.ok") },
  degraded: { status: "warning", message: m("monitoring.state.degraded") },
  down: { status: "error", message: m("monitoring.state.down") },
  stopped: { status: "off", message: m("monitoring.state.stopped") },
  sleeping: { status: "off", message: m("monitoring.state.sleeping") },
  unknown: { status: "unknown", message: m("monitoring.state.unknown") },
  up: { status: "ok", message: m("monitoring.state.up") },
  paused: { status: "off", message: m("monitoring.state.paused") },
};

/** A service's or a check's state, as a dot with its word. */
export function StateDot({ state, className }: { state: string | undefined; className?: string }) {
  const intl = useIntl();
  const s = serviceStates[state ?? "unknown"] ?? serviceStates.unknown;
  if (!s) {
    return null;
  }
  return (
    <StatusDot
      status={s.status}
      label={intl.formatMessage(s.message)}
      {...(className ? { className } : {})}
    />
  );
}

const severityMessages: Record<Severity, MessageDescriptor> = {
  info: m("monitoring.severity.info"),
  notice: m("monitoring.severity.notice"),
  warning: m("monitoring.severity.warning"),
  error: m("monitoring.severity.error"),
  critical: m("monitoring.severity.critical"),
};

const severityVariants: Record<Severity, "neutral" | "info" | "warning" | "danger"> = {
  info: "neutral",
  notice: "info",
  warning: "warning",
  error: "danger",
  critical: "danger",
};

/** How urgent something is, as a badge. */
export function SeverityBadge({ severity }: { severity: string | undefined }) {
  const intl = useIntl();
  const s = (severity && severity in severityMessages ? severity : "info") as Severity;
  return <Badge variant={severityVariants[s]}>{intl.formatMessage(severityMessages[s])}</Badge>;
}

/** Whether an error is the panel refusing the person, rather than something failing. */
export function forbidden(error: unknown): boolean {
  return error instanceof ApiError && (error.status === 403 || error.code === "core.forbidden");
}

/** A country's name in the person's language, from its two-letter code. */
export function countryName(intl: IntlShape, code: string): string {
  if (!code) {
    return intl.formatMessage(m("monitoring.analytics.unknownCountry"));
  }
  try {
    return new Intl.DisplayNames([intl.locale], { type: "region" }).of(code) ?? code;
  } catch {
    return code;
  }
}

/** One fact of a list of them: a label and its value. */
export function Fact({ label, children }: { label: ReactNode; children: ReactNode }) {
  return (
    <div className="flex flex-col gap-0.5">
      <dt className="text-muted-foreground text-xs">{label}</dt>
      <dd className="font-medium tabular-nums">{children}</dd>
    </div>
  );
}
