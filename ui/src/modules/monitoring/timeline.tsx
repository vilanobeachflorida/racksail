import { Link, useSearch } from "@tanstack/react-router";
import { History, LineChart } from "lucide-react";
import { useMemo, useState } from "react";
import { type MessageDescriptor, useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { useResourceList } from "@/app/screens/resources/queries";
import { Card, CardContent } from "@/design/components/ui/card";
import { Alert } from "@/design/components/ui/display";
import {
  Select,
  SelectContent,
  SelectGroup,
  SelectItem,
  SelectLabel,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { eventText, type Severity } from "@/lib/events";
import { useFormat } from "@/lib/format";
import {
  type CheckSpec,
  kindNames,
  type Range,
  typed,
  useChart,
  useKind,
  useSeries,
  useServices,
  useTimelineEvents,
} from "./api";
import { m } from "./ids";
import {
  checkTarget,
  familyGroups,
  groupTitle,
  metricGroups,
  partTargets,
  serverFamilies,
} from "./metrics";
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
import { useSeriesLabels } from "./target-charts";

/** The least urgent events the timeline shows. */
const levels: readonly Severity[] = ["info", "notice", "warning", "error"];

const levelMessages: Record<string, MessageDescriptor> = {
  info: m("monitoring.timeline.levelAll"),
  notice: m("monitoring.timeline.levelNotice"),
  warning: m("monitoring.timeline.levelWarning"),
  error: m("monitoring.timeline.levelError"),
};

/** Something the timeline can chart: what its series are about, the server's being empty. */
interface Choice {
  target: string;
  label: string;
}

/** A heading of the timeline's choices and the choices under it. */
interface ChoiceSection {
  id: string;
  title: MessageDescriptor;
  choices: Choice[];
}

/** The value a choice has in its select, which can't be empty for the server. */
const choiceValue = (target: string) => `t:${target}`;

const byLabel = (a: Choice, b: Choice) => a.label.localeCompare(b.label);

/**
 * What the timeline can chart: the server, its disks, filesystems and
 * network interfaces, what runs, and the checks, as far as the person
 * may see them.
 */
function useChoices(target: string, canServer: boolean): ChoiceSection[] {
  const intl = useIntl();
  const parts = useSeries({ prefix: "system." }, canServer);
  const checks = useSeries({ prefix: "check." });
  const services = useServices();
  const { kind } = useKind(kindNames.check);
  const checkList = useResourceList(kind);
  return useMemo(() => {
    const p = partTargets(parts.data ?? []);
    const part = (
      id: string,
      title: MessageDescriptor,
      word: MessageDescriptor,
      list: string[],
    ) => ({
      id,
      title,
      choices: list.map((name) => ({ target: name, label: intl.formatMessage(word, { name }) })),
    });
    const serviceNames = new Map((services.data ?? []).map((s) => [s.key, s.name]));
    const checkNames = new Map(
      (checkList.data?.items ?? []).map((r) => [r.id, typed<CheckSpec, unknown>(r).spec.name]),
    );
    const checkChoices = [...new Set((checks.data ?? []).map((s) => s.target ?? ""))]
      .filter((t) => t !== "")
      .map((t) => {
        const c = checkTarget(t);
        return {
          target: t,
          label:
            c.service !== undefined
              ? intl.formatMessage(m("monitoring.timeline.serviceCheck"), {
                  service: serviceNames.get(c.service) ?? c.service,
                  check: c.check ?? "",
                })
              : intl.formatMessage(m("monitoring.timeline.check"), {
                  name: checkNames.get(t) ?? t,
                }),
        };
      })
      .sort(byLabel);
    const running = (services.data ?? [])
      .map((s) => ({ target: s.key, label: s.name }))
      .sort(byLabel);
    const sections: ChoiceSection[] = [
      {
        id: "server",
        title: m("monitoring.timeline.server"),
        choices: [{ target: "", label: intl.formatMessage(m("monitoring.timeline.server")) }],
      },
      part("disks", m("monitoring.timeline.disks"), m("monitoring.timeline.disk"), p.disk),
      part(
        "filesystems",
        m("monitoring.timeline.filesystems"),
        m("monitoring.timeline.filesystem"),
        p.filesystem,
      ),
      part(
        "interfaces",
        m("monitoring.timeline.interfaces"),
        m("monitoring.timeline.interface"),
        p.interface,
      ),
      { id: "running", title: m("monitoring.timeline.running"), choices: running },
      { id: "checks", title: m("monitoring.timeline.checks"), choices: checkChoices },
    ];
    // A target a link asked for that isn't listed, or not yet, still shows.
    if (!sections.some((s) => s.choices.some((c) => c.target === target))) {
      sections.push({
        id: "asked",
        title: m("monitoring.timeline.other"),
        choices: [{ target, label: target }],
      });
    }
    return sections.filter((s) => s.choices.length > 0);
  }, [intl, target, parts.data, checks.data, services.data, checkList.data]);
}

function Timeline() {
  const intl = useIntl();
  const f = useFormat();
  const allowed = usePermission();
  const search = useSearch({ strict: false }) as { target?: unknown };
  const [range, setRange] = useState<Range>("24h");
  const [target, setTarget] = useState(typeof search.target === "string" ? search.target : "");
  const [picked, setPicked] = useState("");
  const [level, setLevel] = useState<Severity>("notice");
  const canEvents = allowed("core.event.read");
  const canServer = allowed("monitoring.server.read");
  const choices = useChoices(target, canServer);
  // The server's charts are offered before anything is recorded; another
  // target's are those of the metrics recorded about it.
  const serverModules = useSeries({ prefix: "racksail_" }, target === "" && canServer);
  const targetSeries = useSeries({ target }, target !== "");
  const groups = useMemo(
    () =>
      target === ""
        ? [...familyGroups(serverFamilies), ...metricGroups(serverModules.data ?? [], "")]
        : metricGroups(targetSeries.data ?? [], target),
    [target, serverModules.data, targetSeries.data],
  );
  const group = groups.find((g) => g.id === picked) ?? groups[0];
  const chart = useChart(group?.names ?? [], range, target || undefined, group !== undefined);
  const events = useTimelineEvents(range, { minSeverity: level }, canEvents);
  const overlay = useMemo(() => chartEvents(intl, events.data ?? []), [intl, events.data]);
  const labels = useSeriesLabels();
  const list = events.data ?? [];
  const seriesError = target === "" ? undefined : targetSeries.error;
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
              <Select
                value={choiceValue(target)}
                onValueChange={(v) => {
                  setTarget(v.slice(choiceValue("").length));
                  setPicked("");
                }}
              >
                <SelectTrigger
                  className="w-64"
                  aria-label={intl.formatMessage(m("monitoring.timeline.chart"))}
                >
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {choices.map((section) => (
                    <SelectGroup key={section.id}>
                      <SelectLabel>{intl.formatMessage(section.title)}</SelectLabel>
                      {section.choices.map((c) => (
                        <SelectItem key={c.target} value={choiceValue(c.target)}>
                          {c.label}
                        </SelectItem>
                      ))}
                    </SelectGroup>
                  ))}
                </SelectContent>
              </Select>
              {group ? (
                <Select value={group.id} onValueChange={setPicked}>
                  <SelectTrigger
                    className="w-56"
                    aria-label={intl.formatMessage(m("monitoring.timeline.metric"))}
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {groups.map((g) => (
                      <SelectItem key={g.id} value={g.id}>
                        {groupTitle(intl, g)}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              ) : null}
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
            {seriesError ? (
              <ErrorState
                title={intl.formatMessage(m("monitoring.timeline.chartFailed"))}
                error={seriesError}
                onRetry={() => void targetSeries.refetch()}
              />
            ) : target !== "" && targetSeries.isPending ? (
              <Skeleton className="h-56 w-full" />
            ) : !group ? (
              <EmptyState
                icon={LineChart}
                title={intl.formatMessage(m("monitoring.timeline.nothing"))}
                description={intl.formatMessage(m("monitoring.timeline.nothingHelp"))}
              />
            ) : forbidden(chart.error) ? (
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
                title={groupTitle(intl, group)}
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
