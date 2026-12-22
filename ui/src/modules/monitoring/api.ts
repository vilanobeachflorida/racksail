import { keepPreviousData, useQuery, useQueryClient } from "@tanstack/react-query";
import { type Kind, type Resource, useKinds } from "@/app/screens/resources/kinds";
import { type ApiClient, type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { type EventQuery, listEvents } from "@/lib/api/operations";
import type { paths } from "@/lib/api/schema";
import type { TimelineEvent } from "@/lib/events";
import { useLiveEvents } from "@/lib/live";

/*
 * What the module's screens read from the panel: the overview, charts of
 * metrics, services, logs, alerts, early warnings, the server's security
 * and sites' analytics and bots. Everything reads again when monitoring
 * records something new, which its stream says, rather than on a timer.
 */

export type Overview = Schemas["MonitoringOverview"];
export type Chart = Schemas["MonitoringChart"];
export type ChartSeries = Schemas["MonitoringChartSeries"];
export type SeriesInfo = Schemas["MonitoringSeriesInfo"];
export type Service = Schemas["MonitoringService"];
export type ServiceUnit = Schemas["MonitoringServiceUnit"];
export type ServiceCheck = Schemas["MonitoringServiceCheck"];
export type LogLine = Schemas["MonitoringLogLine"];
export type LogPage = Schemas["MonitoringLogPage"];
export type AlertsView = Schemas["MonitoringAlertsView"];
export type AlertRecord = Schemas["MonitoringAlertRecord"];
export type FiringAlert = Schemas["MonitoringFiringAlert"];
export type AlertReason = Schemas["MonitoringAlertReason"];
export type Warning = Schemas["MonitoringWarning"];
export type SecurityReport = Schemas["MonitoringSecurityReport"];
export type SecurityCheck = Schemas["MonitoringSecurityCheck"];
export type AnalyticsReport = Schemas["MonitoringAnalyticsReport"];
export type Breakdown = Schemas["MonitoringBreakdown"];
export type SiteBots = Schemas["MonitoringSiteBots"];
export type BotRules = Schemas["MonitoringBotRules"];
export type AccessSearch = Schemas["MonitoringAccessSearch"];
export type AccessEntry = Schemas["MonitoringAccessEntry"];
export type SettingsSpec = Schemas["MonitoringSettingsSpec"];
export type SettingsStatus = Schemas["MonitoringSettingsStatus"];
export type CheckSpec = Schemas["MonitoringCheckSpec"];
export type CheckStatus = Schemas["MonitoringCheckStatus"];
export type AlertRuleSpec = Schemas["MonitoringAlertRuleSpec"];
export type AlertRuleStatus = Schemas["MonitoringAlertRuleStatus"];
export type MetricUnit = Schemas["MonitoringMetricInfo"]["unit"];

/** The module's kinds. */
export const kindNames = {
  settings: "monitoring.settings",
  check: "monitoring.check",
  alertRule: "monitoring.alert_rule",
  siteAnalytics: "monitoring.site_analytics",
} as const;

/** The queries of the module's own operations start with this. */
export const monitoringKey = ["monitoring"] as const;

/** Where monitoring says it recorded something new. */
export const pulseStream = "/api/v1/monitoring/stream" satisfies keyof paths;

/** Where new lines of a journal arrive. */
export const logStream = "/api/v1/monitoring/logs/stream" satisfies keyof paths;

/**
 * Reads what the module's screens show again whenever monitoring records
 * something new: every minute's metrics, a check or service going down or
 * coming back, an alert firing or resolving, an early warning.
 */
export function useMonitoringPulse(enabled = true) {
  const queryClient = useQueryClient();
  const reload = () => void queryClient.invalidateQueries({ queryKey: monitoringKey });
  useLiveEvents(enabled ? pulseStream : null, ["pulse"], reload, reload);
}

/** A time range a screen shows, back from now. */
export const ranges = ["1h", "24h", "7d", "30d", "90d"] as const;
export type Range = (typeof ranges)[number];

const rangeSeconds: Record<Range, number> = {
  "1h": 3600,
  "24h": 86400,
  "7d": 7 * 86400,
  "30d": 30 * 86400,
  "90d": 90 * 86400,
};

/** Where a range starts and ends, from now. */
export function rangeBounds(range: Range, now = Date.now()): { from: string; to: string } {
  return {
    from: new Date(now - rangeSeconds[range] * 1000).toISOString(),
    to: new Date(now).toISOString(),
  };
}

/** Monitoring at a glance, as far as the person may see. */
export function useOverview() {
  const api = useApi();
  return useQuery({
    queryKey: [...monitoringKey, "overview"],
    queryFn: () => unwrap(api.GET("/api/v1/monitoring/overview")),
  });
}

/** Metrics about one target over a range: the server's when the target is left out. */
export function useChart(names: readonly string[], range: Range, target?: string, enabled = true) {
  const api = useApi();
  return useQuery({
    queryKey: [...monitoringKey, "chart", names.join(","), target ?? "", range],
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/monitoring/query", {
          params: {
            query: { name: [...names], ...rangeBounds(range), ...(target ? { target } : {}) },
          },
        }),
      ),
    placeholderData: keepPreviousData,
    enabled: enabled && names.length > 0,
  });
}

/** What a list of series asks for; every series the person may see when it asks nothing. */
export interface SeriesFilter {
  /** Only the series about this: a resource's ID, a disk, a mount point, an interface or a check's ID. */
  target?: string;
  /** Only the series about this resource. */
  resource?: string;
  /** Only metrics whose names start with this, such as "system.". */
  prefix?: string;
}

/** How many pages of series a list reads at most, of the most a page holds. */
const seriesPages = 4;
const seriesPageSize = 5000;

/** The series the person may see that a filter selects, by metric, then target. */
export function useSeries(filter: SeriesFilter, enabled = true) {
  const api = useApi();
  return useQuery({
    queryKey: [
      ...monitoringKey,
      "series",
      filter.target ?? "",
      filter.resource ?? "",
      filter.prefix ?? "",
    ],
    queryFn: async (): Promise<SeriesInfo[]> => {
      const out: SeriesInfo[] = [];
      let cursor = "";
      for (let page = 0; page < seriesPages; page++) {
        const list = await unwrap(
          api.GET("/api/v1/monitoring/series", {
            params: {
              query: {
                limit: seriesPageSize,
                ...(filter.target ? { target: filter.target } : {}),
                ...(filter.resource ? { resource: filter.resource } : {}),
                ...(filter.prefix ? { prefix: filter.prefix } : {}),
                ...(cursor ? { cursor } : {}),
              },
            },
          }),
        );
        out.push(...(list.series ?? []));
        if (!list.next) {
          break;
        }
        cursor = list.next;
      }
      return out;
    },
    placeholderData: keepPreviousData,
    enabled,
  });
}

/** Events of the timeline in a range, newest first, for charts and lists. */
export function useTimelineEvents(range: Range, query: EventQuery = {}, enabled = true) {
  const api = useApi();
  return useQuery({
    queryKey: [...monitoringKey, "events", range, JSON.stringify(query)],
    queryFn: async (): Promise<TimelineEvent[]> => {
      const { from, to } = rangeBounds(range);
      const page = await listEvents(api, { limit: 200, ...query, since: from, until: to });
      return page.events ?? [];
    },
    placeholderData: keepPreviousData,
    enabled,
  });
}

/** What runs, as far as the person may see. */
export function useServices() {
  const api = useApi();
  return useQuery({
    queryKey: [...monitoringKey, "services"],
    queryFn: async () =>
      (await unwrap(api.GET("/api/v1/monitoring/services"))).services ?? ([] as Service[]),
  });
}

/** The alerts that fire and when alerts fired over some days. */
export function useAlerts(days = 7, enabled = true) {
  const api = useApi();
  return useQuery({
    queryKey: [...monitoringKey, "alerts", days],
    queryFn: () => unwrap(api.GET("/api/v1/monitoring/alerts", { params: { query: { days } } })),
    enabled,
  });
}

/** The early warnings that hold, and those that cleared in the last week. */
export function useWarnings() {
  const api = useApi();
  return useQuery({
    queryKey: [...monitoringKey, "warnings"],
    queryFn: async () =>
      (await unwrap(api.GET("/api/v1/monitoring/warnings"))).warnings ?? ([] as Warning[]),
  });
}

/** Dismisses a warning of kernel errors until the kernel reports a new error. */
export function dismissWarning(api: ApiClient, id: string): Promise<Warning> {
  return unwrap(api.POST("/api/v1/monitoring/warnings/{id}/dismiss", { params: { path: { id } } }));
}

/** The server's security: events, updates waiting and vulnerabilities known. */
export function useSecurity(days = 7, enabled = true) {
  const api = useApi();
  return useQuery({
    queryKey: [...monitoringKey, "security", days],
    queryFn: () => unwrap(api.GET("/api/v1/monitoring/security", { params: { query: { days } } })),
    enabled,
  });
}

/** Looks for security updates and vulnerabilities right away. */
export function checkSecurity(api: ApiClient): Promise<SecurityCheck> {
  return unwrap(api.POST("/api/v1/monitoring/security/check"));
}

/** What a journal search asks for. */
export interface LogFilter {
  /** An account's journal; the server's own when left out. */
  account?: string;
  units?: string[];
  level?: Schemas["MonitoringLogLine"]["level"];
  grep?: string;
  since?: string;
  until?: string;
}

/** The query a journal search and its live tail send. */
export function logQuery(filter: LogFilter) {
  return {
    ...(filter.account ? { account: filter.account } : {}),
    ...(filter.units && filter.units.length > 0 ? { unit: filter.units } : {}),
    ...(filter.level ? { level: filter.level } : {}),
    ...(filter.grep ? { grep: filter.grep } : {}),
    ...(filter.since ? { since: filter.since } : {}),
    ...(filter.until ? { until: filter.until } : {}),
  };
}

/** A page of a journal, newest lines first. */
export function readLogs(api: ApiClient, filter: LogFilter, limit = 200): Promise<LogPage> {
  return unwrap(
    api.GET("/api/v1/monitoring/logs", {
      params: { query: { ...logQuery(filter), newest: true, limit } },
    }),
  );
}

/** The URL a journal's live tail follows, with the search's filters. */
export function logStreamURL(filter: LogFilter): string {
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(logQuery({ ...filter, since: undefined }))) {
    for (const v of Array.isArray(value) ? value : [value]) {
      params.append(key, String(v));
    }
  }
  const query = params.toString();
  return query ? `${logStream}?${query}` : logStream;
}

/** What a search of a site's access log asks for. */
export interface AccessFilter {
  grep?: string;
  status?: number;
  range: Range;
}

/** Entries of a site's access log, newest first, and the days the archive keeps. */
export function useAccessLog(site: string, filter: AccessFilter, enabled = true) {
  const api = useApi();
  return useQuery({
    queryKey: [
      ...monitoringKey,
      "access",
      site,
      filter.range,
      filter.grep ?? "",
      filter.status ?? 0,
    ],
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/monitoring/sites/{id}/access", {
          params: {
            path: { id: site },
            query: {
              ...rangeBounds(filter.range),
              limit: 200,
              ...(filter.grep ? { grep: filter.grep } : {}),
              ...(filter.status ? { status: filter.status } : {}),
            },
          },
        }),
      ),
    placeholderData: keepPreviousData,
    enabled,
  });
}

/** A site's traffic and, while they are on, its visitor analytics over a range. */
export function useSiteReport(site: string, range: Range) {
  const api = useApi();
  return useQuery({
    queryKey: [...monitoringKey, "report", site, range],
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/monitoring/sites/{id}/analytics", {
          params: { path: { id: site }, query: rangeBounds(range) },
        }),
      ),
    placeholderData: keepPreviousData,
  });
}

/** Who crawls a site and what the edge does with each class of bot. */
export function useSiteBots(site: string, range: Range) {
  const api = useApi();
  return useQuery({
    queryKey: [...monitoringKey, "bots", site, range],
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/monitoring/sites/{id}/bots", {
          params: { path: { id: site }, query: rangeBounds(range) },
        }),
      ),
    placeholderData: keepPreviousData,
  });
}

/** One of the panel's kinds by its name, once the kinds have loaded. */
export function useKind(name: string): {
  kind: Kind | undefined;
  pending: boolean;
  error: unknown;
} {
  const all = useKinds();
  return {
    kind: all.data?.find((k) => k.name === name),
    pending: all.isPending,
    error: all.error,
  };
}

/** A resource with its spec and status read as its kind's schemas say. */
export interface Typed<Spec, State> {
  resource: Resource;
  id: string;
  spec: Spec;
  status: State | undefined;
}

export function typed<Spec, State>(resource: Resource): Typed<Spec, State> {
  return {
    resource,
    id: resource.id,
    spec: resource.spec as Spec,
    status: (resource.status ?? undefined) as State | undefined,
  };
}

/** A list the panel may answer with as null when it's empty, as a list. */
export function list<T>(items: readonly T[] | null | undefined): T[] {
  return items ? [...items] : [];
}
