import { BarChart3, Eye, EyeOff } from "lucide-react";
import { type ReactNode, useMemo, useState } from "react";
import { type IntlShape, type MessageDescriptor, useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { useChangeFlow } from "@/app/screens/changes/flow";
import { createResource, deleteResource } from "@/app/screens/resources/api";
import { useKindLabels } from "@/app/screens/resources/labels";
import { TimeSeries } from "@/design/components/charts/time-series";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Alert, Progress } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState, StatTile } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import type { ResourceContext } from "@/modules/types";
import {
  type Breakdown,
  kindNames,
  type Range,
  useKind,
  useMonitoringPulse,
  useSiteReport,
} from "./api";
import { MonitoringMessages } from "./catalog";
import { m } from "./ids";
import { countryName, RangePicker } from "./parts";

const loading = <Skeleton className="h-64 w-full" />;

const deviceMessages: Record<string, MessageDescriptor> = {
  desktop: m("monitoring.analytics.device.desktop"),
  mobile: m("monitoring.analytics.device.mobile"),
  tablet: m("monitoring.analytics.device.tablet"),
  other: m("monitoring.analytics.device.other"),
};

/** The analytics tab of a site: its traffic, and who visits it while visitor analytics are on. */
export default function SiteAnalyticsTab(props: ResourceContext) {
  return (
    <MonitoringMessages optional fallback={loading}>
      <Analytics {...props} />
    </MonitoringMessages>
  );
}

/** One dimension's top values, each with a bar of its share. */
function TopList({
  title,
  rows,
  name,
  value,
  empty,
}: {
  title: string;
  rows: readonly Breakdown[];
  name: (key: string) => ReactNode;
  value: (row: Breakdown) => number;
  empty: string;
}) {
  const f = useFormat();
  const total = rows.reduce((sum, r) => sum + value(r), 0);
  return (
    <Card>
      <CardHeader>
        <CardTitle className="text-sm">{title}</CardTitle>
      </CardHeader>
      <CardContent>
        {rows.length === 0 ? (
          <p className="text-muted-foreground text-sm">{empty}</p>
        ) : (
          <ul className="flex flex-col gap-2">
            {rows.slice(0, 10).map((r) => {
              const v = value(r);
              return (
                <li key={r.key} className="flex flex-col gap-1">
                  <div className="flex justify-between gap-2 text-sm">
                    <span className="min-w-0 truncate">{name(r.key)}</span>
                    <span className="text-muted-foreground tabular-nums">{f.number(v)}</span>
                  </div>
                  <Progress value={total > 0 ? (100 * v) / total : 0} aria-hidden="true" />
                </li>
              );
            })}
          </ul>
        )}
      </CardContent>
    </Card>
  );
}

function otherName(intl: IntlShape, key: string): string {
  return key === "Other" || key === "" ? intl.formatMessage(m("monitoring.analytics.other")) : key;
}

function Analytics({ resource }: ResourceContext) {
  const intl = useIntl();
  const f = useFormat();
  const api = useApi();
  const allowed = usePermission();
  const labels = useKindLabels();
  useMonitoringPulse();
  const [range, setRange] = useState<Range>("7d");
  const report = useSiteReport(resource.id, range);
  const { kind: analyticsKind } = useKind(kindNames.siteAnalytics);
  const [open, setOpen] = useState(false);
  const [title, setTitle] = useState("");
  const flow = useChangeFlow({ onApplied: () => void report.refetch() });
  const r = report.data;
  const on = Boolean(r?.analytics);
  const series = r?.series ?? [];
  const times = useMemo(() => series.map((p) => p.t), [series]);
  const chartSeries = useMemo(
    () =>
      on
        ? [
            {
              label: intl.formatMessage(m("monitoring.analytics.visitors")),
              values: series.map((p) => p.visitors),
            },
            {
              label: intl.formatMessage(m("monitoring.analytics.pageviews")),
              values: series.map((p) => p.pageviews),
            },
          ]
        : [
            {
              label: intl.formatMessage(m("monitoring.analytics.requests")),
              values: series.map((p) => p.requests),
            },
            {
              label: intl.formatMessage(m("monitoring.analytics.bots")),
              values: series.map((p) => p.bots),
            },
          ],
    [intl, on, series],
  );

  if (report.error) {
    return (
      <ErrorState
        title={intl.formatMessage(m("monitoring.analytics.failed"))}
        error={report.error}
        onRetry={() => void report.refetch()}
      />
    );
  }
  if (!r) {
    return loading;
  }

  const turnOn = () => {
    if (!analyticsKind) {
      return;
    }
    setTitle(intl.formatMessage(m("monitoring.analytics.turnOn")));
    setOpen(true);
    flow
      .preview({
        send: (options) =>
          createResource(
            api,
            analyticsKind,
            { spec: { site: resource.id }, scope: resource.scope },
            options,
          ),
      })
      .catch(() => {});
  };
  const turnOff = () => {
    const id = r.analytics;
    if (!analyticsKind || !id) {
      return;
    }
    setTitle(intl.formatMessage(m("monitoring.analytics.turnOff")));
    setOpen(true);
    flow
      .preview({ send: (options) => deleteResource(api, analyticsKind, id, undefined, options) })
      .catch(() => {});
  };
  const t = r.totals;
  const share = t.requests > 0 ? t.bots / t.requests : 0;
  return (
    <div className="flex flex-col gap-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <p className="max-w-prose text-muted-foreground text-sm">
          {intl.formatMessage(m("monitoring.analytics.description"))}
        </p>
        <div className="flex flex-wrap items-center gap-2">
          <RangePicker value={range} onChange={setRange} choices={["24h", "7d", "30d", "90d"]} />
          {on && allowed("monitoring.site_analytics.delete") ? (
            <Button variant="outline" onClick={turnOff}>
              <EyeOff aria-hidden="true" />
              {intl.formatMessage(m("monitoring.analytics.turnOff"))}
            </Button>
          ) : null}
        </div>
      </div>
      {!on ? (
        <Alert
          tone="info"
          title={intl.formatMessage(m("monitoring.analytics.offTitle"))}
          actions={
            allowed("monitoring.site_analytics.create") && analyticsKind ? (
              <Button size="sm" onClick={turnOn}>
                <Eye aria-hidden="true" />
                {intl.formatMessage(m("monitoring.analytics.turnOn"))}
              </Button>
            ) : null
          }
        >
          {intl.formatMessage(m("monitoring.analytics.offHelp"))}
        </Alert>
      ) : r.off ? (
        <Alert tone="warning" title={intl.formatMessage(m("monitoring.analytics.offEverywhere"))}>
          {intl.formatMessage(m("monitoring.analytics.offEverywhereHelp"))}
        </Alert>
      ) : r.since ? (
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("monitoring.analytics.since"), { when: f.date(new Date(r.since)) })}
        </p>
      ) : null}

      <div className="grid grid-cols-2 gap-4 lg:grid-cols-4">
        {on ? (
          <>
            <StatTile
              label={intl.formatMessage(m("monitoring.analytics.visitors"))}
              value={f.number(t.visitors)}
            />
            <StatTile
              label={intl.formatMessage(m("monitoring.analytics.pageviews"))}
              value={f.number(t.pageviews)}
            />
          </>
        ) : null}
        <StatTile
          label={intl.formatMessage(m("monitoring.analytics.requests"))}
          value={f.number(t.requests)}
        />
        <StatTile
          label={intl.formatMessage(m("monitoring.analytics.bandwidth"))}
          value={f.bytes(t.bytes)}
        />
        <StatTile
          label={intl.formatMessage(m("monitoring.analytics.response"))}
          value={intl.formatMessage(m("monitoring.unit.milliseconds"), {
            value: f.number(t.avgMs, { maximumFractionDigits: 0 }),
          })}
          delta={intl.formatMessage(m("monitoring.analytics.p95"), {
            value: f.number(t.p95Ms, { maximumFractionDigits: 0 }),
          })}
        />
        <StatTile
          label={intl.formatMessage(m("monitoring.analytics.errors"))}
          value={f.number(t.s5xx)}
          delta={intl.formatMessage(m("monitoring.analytics.clientErrors"), { count: t.s4xx })}
        />
        <StatTile
          label={intl.formatMessage(m("monitoring.analytics.botShare"))}
          value={f.percent(share)}
          delta={intl.formatMessage(m("monitoring.analytics.botBytes"), {
            size: f.bytes(t.botBytes),
          })}
        />
      </div>

      {series.length === 0 ? (
        <Alert tone="info" title={intl.formatMessage(m("monitoring.analytics.empty"))}>
          {intl.formatMessage(m("monitoring.analytics.emptyHelp"))}
        </Alert>
      ) : (
        <Card>
          <CardContent className="pt-4">
            <TimeSeries
              title={intl.formatMessage(
                on
                  ? m("monitoring.analytics.visitorsChart")
                  : m("monitoring.analytics.trafficChart"),
              )}
              times={times}
              series={chartSeries}
              format={(v) => f.compact(v)}
            />
          </CardContent>
        </Card>
      )}

      <div className="grid gap-4 md:grid-cols-2 xl:grid-cols-3">
        {on ? (
          <>
            <TopList
              title={intl.formatMessage(m("monitoring.analytics.pages"))}
              rows={r.pages ?? []}
              name={(k) => <span className="font-mono text-xs">{k}</span>}
              value={(row) => row.hits}
              empty={intl.formatMessage(m("monitoring.analytics.none"))}
            />
            <TopList
              title={intl.formatMessage(m("monitoring.analytics.referrers"))}
              rows={r.referrers ?? []}
              name={(k) => (k === "" ? intl.formatMessage(m("monitoring.analytics.direct")) : k)}
              value={(row) => row.hits}
              empty={intl.formatMessage(m("monitoring.analytics.none"))}
            />
            <TopList
              title={intl.formatMessage(m("monitoring.analytics.countries"))}
              rows={r.countries ?? []}
              name={(k) => countryName(intl, k)}
              value={(row) => row.visitors}
              empty={intl.formatMessage(m("monitoring.analytics.none"))}
            />
            <TopList
              title={intl.formatMessage(m("monitoring.analytics.devices"))}
              rows={r.devices ?? []}
              name={(k) => {
                const d = deviceMessages[k];
                return d ? intl.formatMessage(d) : k;
              }}
              value={(row) => row.visitors}
              empty={intl.formatMessage(m("monitoring.analytics.none"))}
            />
            <TopList
              title={intl.formatMessage(m("monitoring.analytics.browsers"))}
              rows={r.browsers ?? []}
              name={(k) => otherName(intl, k)}
              value={(row) => row.visitors}
              empty={intl.formatMessage(m("monitoring.analytics.none"))}
            />
            <TopList
              title={intl.formatMessage(m("monitoring.analytics.systems"))}
              rows={r.systems ?? []}
              name={(k) => otherName(intl, k)}
              value={(row) => row.visitors}
              empty={intl.formatMessage(m("monitoring.analytics.none"))}
            />
          </>
        ) : null}
        <TopList
          title={intl.formatMessage(m("monitoring.analytics.statuses"))}
          rows={r.statuses ?? []}
          name={(k) => <span className="tabular-nums">{k}</span>}
          value={(row) => row.hits}
          empty={intl.formatMessage(m("monitoring.analytics.none"))}
        />
      </div>
      <p className="flex items-center gap-2 text-muted-foreground text-xs">
        <BarChart3 className="size-4" aria-hidden="true" />
        {intl.formatMessage(m("monitoring.analytics.privacy"))}
      </p>
      <ChangeDialog
        open={open}
        onOpenChange={setOpen}
        title={title}
        flow={flow}
        kindLabel={labels.kind}
        resourceName={labels.resourceName}
      />
    </div>
  );
}
