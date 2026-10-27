import { Link } from "@tanstack/react-router";
import { History } from "lucide-react";
import { useCallback, useMemo, useState } from "react";
import { type MessageDescriptor, useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Card, CardContent } from "@/design/components/ui/card";
import { Alert } from "@/design/components/ui/display";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { eventText, type Severity } from "@/lib/events";
import { useFormat } from "@/lib/format";
import { type Range, useChart, useTimelineEvents } from "./api";
import { m } from "./ids";
import {
  chartEvents,
  forbidden,
  Gate,
  MetricChart,
  MonitoringScreen,
  RangePicker,
  ScreenHeader,
  Section,
  SeverityBadge,
} from "./parts";

/** What the timeline can chart under its events. */
const charts = {
  cpu: { names: ["system.cpu"], title: m("monitoring.metric.cpu") },
  memory: { names: ["system.memory.percent"], title: m("monitoring.metric.memory") },
  load: { names: ["system.load"], title: m("monitoring.metric.load") },
  swap: { names: ["system.swap"], title: m("monitoring.metric.swap") },
  pressure: {
    names: ["system.pressure.cpu", "system.pressure.memory", "system.pressure.io"],
    title: m("monitoring.metric.pressure"),
  },
} as const;
type ChartId = keyof typeof charts;

const metricLabels: Record<string, MessageDescriptor> = {
  "system.cpu": m("monitoring.metric.cpu"),
  "system.memory.percent": m("monitoring.metric.memory"),
  "system.load": m("monitoring.metric.load"),
  "system.swap": m("monitoring.metric.swap"),
  "system.pressure.cpu": m("monitoring.metric.pressureCpu"),
  "system.pressure.memory": m("monitoring.metric.pressureMemory"),
  "system.pressure.io": m("monitoring.metric.pressureIo"),
};

/** The least urgent events the timeline shows. */
const levels: readonly Severity[] = ["info", "notice", "warning", "error"];

const levelMessages: Record<string, MessageDescriptor> = {
  info: m("monitoring.timeline.levelAll"),
  notice: m("monitoring.timeline.levelNotice"),
  warning: m("monitoring.timeline.levelWarning"),
  error: m("monitoring.timeline.levelError"),
};

function Timeline() {
  const intl = useIntl();
  const f = useFormat();
  const allowed = usePermission();
  const [range, setRange] = useState<Range>("24h");
  const [what, setWhat] = useState<ChartId>("cpu");
  const [level, setLevel] = useState<Severity>("notice");
  const canEvents = allowed("core.event.read");
  const chart = useChart(charts[what].names, range);
  const events = useTimelineEvents(range, { minSeverity: level }, canEvents);
  const overlay = useMemo(() => chartEvents(intl, events.data ?? []), [intl, events.data]);
  const labels = useCallback(
    (name: string) => {
      const label = metricLabels[name];
      return label ? intl.formatMessage(label) : name;
    },
    [intl],
  );
  const list = events.data ?? [];
  return (
    <Gate pending={false} error={null} failed="">
      <div className="mx-auto flex max-w-6xl flex-col gap-6">
        <ScreenHeader
          title={intl.formatMessage(m("monitoring.timeline.title"))}
          description={intl.formatMessage(m("monitoring.timeline.description"))}
          actions={<RangePicker value={range} onChange={setRange} />}
        />
        <Card>
          <CardContent className="flex flex-col gap-4 pt-4">
            <div className="flex flex-wrap items-center gap-3">
              <Select value={what} onValueChange={(v) => setWhat(v as ChartId)}>
                <SelectTrigger
                  className="w-56"
                  aria-label={intl.formatMessage(m("monitoring.timeline.chart"))}
                >
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {(Object.keys(charts) as ChartId[]).map((id) => (
                    <SelectItem key={id} value={id}>
                      {intl.formatMessage(charts[id].title)}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
              {canEvents ? (
                <Select value={level} onValueChange={(v) => setLevel(v as Severity)}>
                  <SelectTrigger
                    className="w-56"
                    aria-label={intl.formatMessage(m("monitoring.timeline.level"))}
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {levels.map((l) => (
                      <SelectItem key={l} value={l}>
                        {intl.formatMessage(levelMessages[l] as MessageDescriptor)}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              ) : null}
            </div>
            {forbidden(chart.error) ? (
              <Alert tone="info" title={intl.formatMessage(m("monitoring.timeline.noServer"))}>
                {intl.formatMessage(m("monitoring.timeline.noServerHelp"))}
              </Alert>
            ) : chart.error ? (
              <ErrorState
                title={intl.formatMessage(m("monitoring.timeline.chartFailed"))}
                error={chart.error}
                onRetry={() => void chart.refetch()}
              />
            ) : chart.isPending ? (
              <Skeleton className="h-56 w-full" />
            ) : (
              <MetricChart
                title={intl.formatMessage(charts[what].title)}
                chart={chart.data}
                labels={labels}
                events={overlay}
              />
            )}
          </CardContent>
        </Card>
        {canEvents ? (
          <Section
            title={intl.formatMessage(m("monitoring.timeline.events"))}
            description={intl.formatMessage(m("monitoring.timeline.eventsHelp"))}
            actions={
              <Link
                to="/events"
                className="text-primary text-sm hover:underline focus-visible:focus-ring"
              >
                {intl.formatMessage(m("monitoring.timeline.allEvents"))}
              </Link>
            }
          >
            {events.error ? (
              <ErrorState
                title={intl.formatMessage(m("monitoring.timeline.eventsFailed"))}
                error={events.error}
                onRetry={() => void events.refetch()}
              />
            ) : events.isPending ? (
              <Skeleton className="h-32 w-full" />
            ) : list.length === 0 ? (
              <EmptyState
                icon={History}
                title={intl.formatMessage(m("monitoring.timeline.empty"))}
              />
            ) : (
              <ol className="flex flex-col divide-y divide-border rounded-lg border border-border">
                {list.map((e) => (
                  <li key={e.id} className="flex flex-wrap items-start gap-3 px-4 py-3">
                    <time
                      dateTime={e.time}
                      className="w-40 shrink-0 text-muted-foreground text-sm tabular-nums"
                    >
                      {f.dateTime(new Date(e.time))}
                    </time>
                    <SeverityBadge severity={e.severity} />
                    <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                      <span className="text-sm">{eventText(intl, e)}</span>
                      <span className="font-mono text-muted-foreground text-xs">{e.type}</span>
                    </div>
                  </li>
                ))}
              </ol>
            )}
          </Section>
        ) : null}
      </div>
    </Gate>
  );
}

export default function TimelineScreen() {
  return (
    <MonitoringScreen>
      <Timeline />
    </MonitoringScreen>
  );
}
