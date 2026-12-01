import { Link } from "@tanstack/react-router";
import {
  Activity,
  Bell,
  Cpu,
  HardDrive,
  HeartPulse,
  History,
  MemoryStick,
  ShieldAlert,
  TriangleAlert,
} from "lucide-react";
import { type ReactNode, useCallback, useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent } from "@/design/components/ui/card";
import { Alert, Progress } from "@/design/components/ui/display";
import { EmptyState, StatTile } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useFormat } from "@/lib/format";
import {
  type Range,
  useAlerts,
  useChart,
  useOverview,
  useServices,
  useTimelineEvents,
  useWarnings,
} from "./api";
import { m } from "./ids";
import {
  base,
  chartEvents,
  Gate,
  MetricChart,
  MonitoringScreen,
  RangePicker,
  ScreenHeader,
  Section,
} from "./parts";
import { alertReasonText, serviceCheckProblem, warningText } from "./texts";

interface Attention {
  key: string;
  tone: "danger" | "warning" | "info";
  title: string;
  body?: ReactNode;
  to: string;
  open: string;
}

/** What needs someone's attention now, the most urgent first. */
function useAttention(): Attention[] {
  const intl = useIntl();
  const f = useFormat();
  const allowed = usePermission();
  const alerts = useAlerts(0, allowed("monitoring.alert_rule.read"));
  const warnings = useWarnings();
  const services = useServices();
  const out: Attention[] = [];
  for (const a of alerts.data?.firing ?? []) {
    out.push({
      key: `alert-${a.rule}`,
      tone: a.severity === "error" || a.severity === "critical" ? "danger" : "warning",
      title: intl.formatMessage(m("monitoring.overview.alertFiring"), { name: a.name }),
      body: alertReasonText(intl, f, a.reason, a.value, a.detail),
      to: `${base}/alerts`,
      open: intl.formatMessage(m("monitoring.overview.openAlerts")),
    });
  }
  for (const s of services.data ?? []) {
    if (s.state === "down" || s.state === "degraded") {
      out.push({
        key: `service-${s.key}`,
        tone: s.state === "down" ? "danger" : "warning",
        title: intl.formatMessage(
          s.state === "down"
            ? m("monitoring.overview.serviceDown")
            : m("monitoring.overview.serviceDegraded"),
          { name: s.name },
        ),
        body: intl.formatList(
          (s.checks ?? []).flatMap((c) => {
            const problem = c.state === "down" ? serviceCheckProblem(intl, c) : undefined;
            return problem
              ? [
                  intl.formatMessage(m("monitoring.overview.checkProblem"), {
                    name: c.name,
                    problem,
                  }),
                ]
              : [];
          }),
          { type: "unit" },
        ),
        to: `${base}/services`,
        open: intl.formatMessage(m("monitoring.overview.openServices")),
      });
    }
  }
  for (const w of warnings.data ?? []) {
    if (w.cleared) {
      continue;
    }
    const text = warningText(intl, f, w);
    out.push({
      key: `warning-${w.id}`,
      tone: w.severity === "error" || w.severity === "critical" ? "danger" : "warning",
      title: text.title,
      body: text.message,
      to: `${base}/alerts`,
      open: intl.formatMessage(m("monitoring.overview.openWarnings")),
    });
  }
  const rank = { danger: 0, warning: 1, info: 2 };
  return out.sort((a, b) => rank[a.tone] - rank[b.tone]);
}

function Overview() {
  const intl = useIntl();
  const f = useFormat();
  const allowed = usePermission();
  const overview = useOverview();
  const attention = useAttention();
  const [range, setRange] = useState<Range>("24h");
  const o = overview.data;
  const system = o?.system;
  const chart = useChart(
    ["system.cpu", "system.memory.percent"],
    range,
    undefined,
    Boolean(system),
  );
  const load = useChart(["system.load"], range, undefined, Boolean(system));
  const events = useTimelineEvents(range, { minSeverity: "warning" }, allowed("core.event.read"));
  const overlay = useMemo(() => chartEvents(intl, events.data ?? []), [intl, events.data]);
  const labels = useCallback(
    (name: string) =>
      intl.formatMessage(
        name === "system.cpu"
          ? m("monitoring.metric.cpu")
          : name === "system.load"
            ? m("monitoring.metric.load")
            : m("monitoring.metric.memory"),
      ),
    [intl],
  );
  const top = o?.top ?? [];
  return (
    <Gate
      pending={overview.isPending}
      error={overview.error}
      failed={intl.formatMessage(m("monitoring.overview.failed"))}
      onRetry={() => void overview.refetch()}
    >
      <div className="mx-auto flex max-w-6xl flex-col gap-6">
        <ScreenHeader
          title={intl.formatMessage(m("monitoring.overview.title"))}
          description={intl.formatMessage(m("monitoring.overview.description"))}
          actions={
            <Button asChild variant="outline">
              <Link to={`${base}/timeline`}>
                <History aria-hidden="true" />
                {intl.formatMessage(m("monitoring.overview.timeline"))}
              </Link>
            </Button>
          }
        />
        {o && !o.running ? (
          <Alert tone="info" title={intl.formatMessage(m("monitoring.overview.notRunning"))}>
            {intl.formatMessage(m("monitoring.overview.notRunningHelp"))}
          </Alert>
        ) : o && !o.collected ? (
          <Alert tone="info" title={intl.formatMessage(m("monitoring.overview.firstRound"))}>
            {intl.formatMessage(m("monitoring.overview.firstRoundHelp"))}
          </Alert>
        ) : null}
        <div className="grid grid-cols-2 gap-4 lg:grid-cols-4">
          {system ? (
            <>
              <StatTile
                icon={Cpu}
                label={intl.formatMessage(m("monitoring.overview.cpu"))}
                value={system.cpu === undefined ? f.none : f.percent(system.cpu / 100)}
                delta={intl.formatMessage(m("monitoring.overview.cpus"), { count: system.cpus })}
              />
              <StatTile
                icon={MemoryStick}
                label={intl.formatMessage(m("monitoring.overview.memory"))}
                value={
                  system.memoryPercent === undefined
                    ? f.none
                    : f.percent(system.memoryPercent / 100)
                }
                delta={intl.formatMessage(m("monitoring.overview.memoryOf"), {
                  used: f.bytes(system.memoryUsed ?? 0, { binary: true }),
                  total: f.bytes(system.memoryTotal, { binary: true }),
                })}
              />
            </>
          ) : null}
          <StatTile
            icon={HeartPulse}
            label={intl.formatMessage(m("monitoring.overview.services"))}
            value={f.number(o?.services ?? 0)}
            delta={intl.formatMessage(m("monitoring.overview.servicesDown"), {
              count: o?.servicesDown ?? 0,
            })}
          />
          <StatTile
            icon={Activity}
            label={intl.formatMessage(m("monitoring.overview.checks"))}
            value={f.number(o?.checks ?? 0)}
            delta={intl.formatMessage(m("monitoring.overview.checksDown"), {
              count: o?.checksDown ?? 0,
            })}
          />
          <StatTile
            icon={Bell}
            label={intl.formatMessage(m("monitoring.overview.alerts"))}
            value={f.number(o?.alertsFiring ?? 0)}
            delta={intl.formatMessage(m("monitoring.overview.alertsHelp"))}
          />
          <StatTile
            icon={TriangleAlert}
            label={intl.formatMessage(m("monitoring.overview.warnings"))}
            value={f.number(o?.warnings ?? 0)}
            delta={intl.formatMessage(m("monitoring.overview.warningsHelp"))}
          />
        </div>

        <Section title={intl.formatMessage(m("monitoring.overview.attention"))}>
          {attention.length === 0 ? (
            <Alert tone="success" title={intl.formatMessage(m("monitoring.overview.allWell"))}>
              {intl.formatMessage(m("monitoring.overview.allWellHelp"))}
            </Alert>
          ) : (
            <ul className="flex flex-col gap-2">
              {attention.map((a) => (
                <li key={a.key}>
                  <Alert
                    tone={a.tone}
                    title={a.title}
                    actions={
                      <Button asChild size="sm" variant="outline">
                        <Link to={a.to}>{a.open}</Link>
                      </Button>
                    }
                  >
                    {a.body || null}
                  </Alert>
                </li>
              ))}
            </ul>
          )}
        </Section>

        {system ? (
          <Section
            title={intl.formatMessage(m("monitoring.overview.server"))}
            description={
              o?.collected
                ? intl.formatMessage(m("monitoring.overview.collected"), {
                    when: f.relative(new Date(o.collected)),
                  })
                : undefined
            }
            actions={<RangePicker value={range} onChange={setRange} />}
          >
            <Card>
              <CardContent className="flex flex-col gap-6 pt-4">
                <MetricChart
                  title={intl.formatMessage(m("monitoring.overview.usage"))}
                  chart={chart.data}
                  labels={labels}
                  events={overlay}
                />
                <MetricChart
                  title={intl.formatMessage(m("monitoring.metric.load"))}
                  chart={load.data}
                  labels={labels}
                  events={overlay}
                  height={160}
                />
              </CardContent>
            </Card>
            <Card>
              <CardContent className="flex flex-col gap-3 pt-4">
                <h3 className="flex items-center gap-2 font-medium text-sm">
                  <HardDrive className="size-4 text-muted-foreground" aria-hidden="true" />
                  {intl.formatMessage(m("monitoring.overview.filesystems"))}
                </h3>
                <ul className="flex flex-col gap-3">
                  {(system.filesystems ?? []).map((fs) => {
                    const share = fs.percent / 100;
                    const text = intl.formatMessage(m("monitoring.overview.filesystemUse"), {
                      used: f.bytes(fs.used, { binary: true }),
                      size: f.bytes(fs.size, { binary: true }),
                      percent: f.percent(share, 0),
                    });
                    return (
                      <li key={fs.mount} className="flex flex-col gap-1">
                        <div className="flex justify-between gap-2 text-sm">
                          <span className="font-mono">{fs.mount}</span>
                          <span className="text-muted-foreground tabular-nums">{text}</span>
                        </div>
                        <Progress
                          value={fs.percent}
                          tone={share >= 0.9 ? "danger" : share >= 0.8 ? "warning" : "accent"}
                          aria-label={`${fs.mount}: ${text}`}
                        />
                      </li>
                    );
                  })}
                </ul>
              </CardContent>
            </Card>
          </Section>
        ) : null}

        <Section title={intl.formatMessage(m("monitoring.overview.top"))}>
          {top.length === 0 ? (
            <EmptyState
              icon={Cpu}
              title={intl.formatMessage(m("monitoring.overview.topEmpty"))}
              description={intl.formatMessage(m("monitoring.overview.topEmptyHelp"))}
            />
          ) : (
            <Table aria-label={intl.formatMessage(m("monitoring.overview.top"))}>
              <TableHeader>
                <TableRow>
                  <TableHead>{intl.formatMessage(m("monitoring.overview.topName"))}</TableHead>
                  <TableHead className="text-end">
                    {intl.formatMessage(m("monitoring.overview.cpu"))}
                  </TableHead>
                  <TableHead className="text-end">
                    {intl.formatMessage(m("monitoring.overview.memory"))}
                  </TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {top.map((t) => (
                  <TableRow key={t.key}>
                    <TableCell className="font-medium">{t.name}</TableCell>
                    <TableCell className="text-end tabular-nums">
                      {f.percent(t.cpu / 100)}
                    </TableCell>
                    <TableCell className="text-end tabular-nums">
                      {f.bytes(t.memory, { binary: true })}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </Section>

        {o?.securityUpdates !== undefined || o?.vulnerabilities !== undefined ? (
          <Section title={intl.formatMessage(m("monitoring.overview.security"))}>
            <Card>
              <CardContent className="flex flex-wrap items-center justify-between gap-4 pt-4">
                <div className="flex items-center gap-3">
                  <ShieldAlert className="size-5 text-muted-foreground" aria-hidden="true" />
                  <p>
                    {intl.formatMessage(m("monitoring.overview.securitySummary"), {
                      updates: o?.securityUpdates ?? 0,
                      vulnerabilities: o?.vulnerabilities ?? 0,
                    })}
                  </p>
                </div>
                <Button asChild variant="outline">
                  <Link to={`${base}/security`}>
                    {intl.formatMessage(m("monitoring.overview.openSecurity"))}
                  </Link>
                </Button>
              </CardContent>
            </Card>
          </Section>
        ) : null}
      </div>
    </Gate>
  );
}

export default function OverviewScreen() {
  return (
    <MonitoringScreen>
      <Overview />
    </MonitoringScreen>
  );
}
