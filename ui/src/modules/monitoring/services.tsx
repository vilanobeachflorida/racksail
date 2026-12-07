import { Link } from "@tanstack/react-router";
import { Activity, HeartPulse, Play, Plus } from "lucide-react";
import { useId, useMemo, useState } from "react";
import { type MessageDescriptor, useIntl } from "react-intl";
import { useModules, usePermission } from "@/app/modules";
import { useResourceChanges } from "@/app/screens/resources/actions";
import { moduleName } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { Switch } from "@/design/components/ui/choice";
import { Badge } from "@/design/components/ui/display";
import { Label } from "@/design/components/ui/field";
import { EmptyState } from "@/design/components/ui/states";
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
  type CheckSpec,
  type CheckStatus,
  kindNames,
  type Service,
  typed,
  useKind,
  useServices,
} from "./api";
import { m } from "./ids";
import {
  base,
  Gate,
  MonitoringScreen,
  ScreenHeader,
  Section,
  StateDot,
  useMilliseconds,
} from "./parts";
import { checkProblemText, serviceCheckProblem } from "./texts";

const checkTypes: Record<string, MessageDescriptor> = {
  http: m("monitoring.kinds.check.values.type.http"),
  tcp: m("monitoring.kinds.check.values.type.tcp"),
  tls: m("monitoring.kinds.check.values.type.tls"),
  dns: m("monitoring.kinds.check.values.type.dns"),
  unit: m("monitoring.kinds.check.values.type.unit"),
};

const unitActive = new Set(["active", "reloading", "activating"]);

/** A service's units, each with how systemd says it is. */
function Units({ service }: { service: Service }) {
  const intl = useIntl();
  const units = service.units ?? [];
  if (units.length === 0) {
    return (
      <span className="text-muted-foreground">
        {intl.formatMessage(m("monitoring.services.noUnits"))}
      </span>
    );
  }
  return (
    <ul className="flex flex-col gap-0.5">
      {units.map((u) => (
        <li key={u.name} className="flex flex-wrap items-center gap-2 text-xs">
          <span className="font-mono">{u.name}</span>
          <Badge
            variant={
              u.activeState === "failed"
                ? "danger"
                : unitActive.has(u.activeState)
                  ? "neutral"
                  : "outline"
            }
          >
            {u.subState ? `${u.activeState} (${u.subState})` : u.activeState}
          </Badge>
          {u.restarts ? (
            <span className="text-muted-foreground">
              {intl.formatMessage(m("monitoring.services.restarts"), { count: u.restarts })}
            </span>
          ) : null}
        </li>
      ))}
    </ul>
  );
}

/** A service's health checks, each with how its last run went. */
function Checks({ service }: { service: Service }) {
  const intl = useIntl();
  const ms = useMilliseconds();
  const checks = service.checks ?? [];
  if (checks.length === 0) {
    return (
      <span className="text-muted-foreground">
        {intl.formatMessage(m("monitoring.services.noChecks"))}
      </span>
    );
  }
  return (
    <ul className="flex flex-col gap-1">
      {checks.map((c) => {
        const problem = serviceCheckProblem(intl, c);
        return (
          <li key={c.name} className="flex flex-col text-xs">
            <span className="flex flex-wrap items-center gap-2">
              <StateDot state={c.state} />
              <span>{c.name}</span>
              {c.latencyMs ? (
                <span className="text-muted-foreground tabular-nums">{ms(c.latencyMs)}</span>
              ) : null}
            </span>
            {problem ? <span className="text-muted-foreground">{problem}</span> : null}
          </li>
        );
      })}
    </ul>
  );
}

function ServiceTable({ services, all }: { services: Service[]; all: Service[] }) {
  const intl = useIntl();
  const modules = useModules();
  const f = useFormat();
  const names = useMemo(
    () => new Map(all.filter((s) => s.resource).map((s) => [s.resource as string, s.name])),
    [all],
  );
  return (
    <Table aria-label={intl.formatMessage(m("monitoring.services.title"))}>
      <TableHeader>
        <TableRow>
          <TableHead>{intl.formatMessage(m("monitoring.services.name"))}</TableHead>
          <TableHead>{intl.formatMessage(m("monitoring.services.state"))}</TableHead>
          <TableHead>{intl.formatMessage(m("monitoring.services.units"))}</TableHead>
          <TableHead>{intl.formatMessage(m("monitoring.services.checks"))}</TableHead>
          <TableHead className="text-end">
            {intl.formatMessage(m("monitoring.services.cpu"))}
          </TableHead>
          <TableHead className="text-end">
            {intl.formatMessage(m("monitoring.services.memory"))}
          </TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {services.map((s) => (
          <TableRow key={s.key}>
            <TableCell>
              <div className="flex flex-col gap-1">
                <span className="font-medium">{s.name}</span>
                <span className="text-muted-foreground text-xs">
                  {s.module === "core"
                    ? intl.formatMessage(m("monitoring.services.core"))
                    : intl.formatMessage(m("monitoring.services.module"), {
                        module: moduleName(intl, modules, s.module, m("monitoring.services.core")),
                      })}
                </span>
                {(s.dependsOn ?? []).length > 0 ? (
                  <span className="text-muted-foreground text-xs">
                    {intl.formatMessage(m("monitoring.services.dependsOn"), {
                      names: intl.formatList((s.dependsOn ?? []).map((id) => names.get(id) ?? id)),
                    })}
                  </span>
                ) : null}
                <Link
                  to={`${base}/timeline`}
                  search={{ target: s.key }}
                  aria-label={intl.formatMessage(m("monitoring.services.chartOf"), {
                    name: s.name,
                  })}
                  className="w-fit text-primary text-xs hover:underline focus-visible:focus-ring"
                >
                  {intl.formatMessage(m("monitoring.services.chart"))}
                </Link>
              </div>
            </TableCell>
            <TableCell>
              <StateDot state={s.state} />
            </TableCell>
            <TableCell>
              <Units service={s} />
            </TableCell>
            <TableCell>
              <Checks service={s} />
            </TableCell>
            <TableCell className="text-end tabular-nums">
              {s.cpu === undefined ? f.none : f.percent(s.cpu / 100)}
            </TableCell>
            <TableCell className="text-end tabular-nums">
              {s.memory === undefined ? f.none : f.bytes(s.memory, { binary: true })}
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}

/** The checks people added: pages, ports, certificates, names and units. */
function CheckList() {
  const intl = useIntl();
  const f = useFormat();
  const ms = useMilliseconds();
  const allowed = usePermission();
  const { kind } = useKind(kindNames.check);
  const list = useResourceList(kind);
  const changes = useResourceChanges();
  const checks = (list.data?.items ?? [])
    .filter((r) => !r.deletedAt)
    .map((r) => typed<CheckSpec, CheckStatus>(r))
    .sort((a, b) => a.spec.name.localeCompare(b.spec.name));
  const run = kind?.actions?.find((a) => a.name === "run");
  return (
    <Section
      title={intl.formatMessage(m("monitoring.checks.title"))}
      description={intl.formatMessage(m("monitoring.checks.description"))}
      actions={
        allowed("monitoring.check.create") && checks.length > 0 ? (
          <Button asChild variant="outline">
            <Link to={`${base}/checks/new`}>
              <Plus aria-hidden="true" />
              {intl.formatMessage(m("monitoring.checks.new"))}
            </Link>
          </Button>
        ) : null
      }
    >
      {changes.dialog}
      {checks.length === 0 ? (
        <EmptyState
          icon={Activity}
          title={intl.formatMessage(m("monitoring.checks.empty"))}
          description={intl.formatMessage(m("monitoring.checks.emptyHelp"))}
          action={
            allowed("monitoring.check.create") ? (
              <Button asChild>
                <Link to={`${base}/checks/new`}>
                  {intl.formatMessage(m("monitoring.checks.new"))}
                </Link>
              </Button>
            ) : null
          }
        />
      ) : (
        <Table aria-label={intl.formatMessage(m("monitoring.checks.title"))}>
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m("monitoring.checks.name"))}</TableHead>
              <TableHead>{intl.formatMessage(m("monitoring.services.state"))}</TableHead>
              <TableHead>{intl.formatMessage(m("monitoring.checks.lastRun"))}</TableHead>
              <TableHead className="text-end">
                {intl.formatMessage(m("monitoring.checks.uptime"))}
              </TableHead>
              <TableHead>
                <span className="sr-only">
                  {intl.formatMessage(m("monitoring.checks.actions"))}
                </span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {checks.map((c) => (
              <TableRow key={c.id}>
                <TableCell>
                  <div className="flex flex-col gap-0.5">
                    <Link
                      to={`${base}/checks/${c.id}`}
                      className="font-medium hover:underline focus-visible:focus-ring"
                    >
                      {c.spec.name}
                    </Link>
                    <span className="flex flex-wrap items-center gap-2 text-muted-foreground text-xs">
                      <Badge variant="outline">
                        {checkTypes[c.spec.type]
                          ? intl.formatMessage(checkTypes[c.spec.type] as MessageDescriptor)
                          : c.spec.type}
                      </Badge>
                      <span className="break-all font-mono">{c.spec.target}</span>
                    </span>
                  </div>
                </TableCell>
                <TableCell>
                  <div className="flex flex-col gap-0.5">
                    <StateDot state={c.status?.state} />
                    {c.status?.lastError || c.status?.lastProblem ? (
                      <span className="text-muted-foreground text-xs">
                        {checkProblemText(intl, {
                          ...(c.status.lastProblem ? { problem: c.status.lastProblem } : {}),
                          ...(c.status.lastDetail ? { detail: c.status.lastDetail } : {}),
                          ...(c.spec.expect ? { expect: c.spec.expect } : {}),
                          ...(c.status.lastError ? { error: c.status.lastError } : {}),
                          ...(c.status.certificate
                            ? { certificateDays: c.status.certificate.days }
                            : {}),
                          type: c.spec.type,
                        })}
                      </span>
                    ) : null}
                  </div>
                </TableCell>
                <TableCell className="text-sm">
                  {c.status?.lastRun ? (
                    <span className="flex flex-col">
                      <time dateTime={c.status.lastRun}>
                        {f.relative(new Date(c.status.lastRun))}
                      </time>
                      {c.status.latencyMs ? (
                        <span className="text-muted-foreground text-xs tabular-nums">
                          {ms(c.status.latencyMs)}
                        </span>
                      ) : null}
                    </span>
                  ) : (
                    <span className="text-muted-foreground">
                      {intl.formatMessage(m("monitoring.checks.never"))}
                    </span>
                  )}
                </TableCell>
                <TableCell className="text-end tabular-nums">
                  {c.status?.uptime?.day === undefined
                    ? f.none
                    : f.percent(c.status.uptime.day / 100)}
                </TableCell>
                <TableCell className="text-end">
                  {kind && run && allowed("monitoring.check.run") ? (
                    <Button
                      aria-haspopup="dialog"
                      size="sm"
                      variant="outline"
                      onClick={() => changes.launch({ kind, resources: [c.resource], action: run })}
                    >
                      <Play aria-hidden="true" />
                      {intl.formatMessage(m("monitoring.checks.run"))}
                    </Button>
                  ) : null}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
    </Section>
  );
}

function Services() {
  const intl = useIntl();
  const services = useServices();
  const [problems, setProblems] = useState(false);
  const problemsId = useId();
  const all = services.data ?? [];
  const shown = problems ? all.filter((s) => s.state === "down" || s.state === "degraded") : all;
  return (
    <Gate
      pending={services.isPending}
      error={services.error}
      failed={intl.formatMessage(m("monitoring.services.failed"))}
      onRetry={() => void services.refetch()}
    >
      <div className="mx-auto flex max-w-6xl flex-col gap-6">
        <ScreenHeader
          title={intl.formatMessage(m("monitoring.services.title"))}
          description={intl.formatMessage(m("monitoring.services.description"))}
        />
        <Section
          title={intl.formatMessage(m("monitoring.services.running"))}
          actions={
            <div className="flex items-center gap-2">
              <Switch id={problemsId} checked={problems} onCheckedChange={setProblems} />
              <Label htmlFor={problemsId}>
                {intl.formatMessage(m("monitoring.services.onlyProblems"))}
              </Label>
            </div>
          }
        >
          {shown.length === 0 ? (
            <EmptyState
              icon={HeartPulse}
              title={intl.formatMessage(
                problems ? m("monitoring.services.noProblems") : m("monitoring.services.empty"),
              )}
            />
          ) : (
            <ServiceTable services={shown} all={all} />
          )}
        </Section>
        <CheckList />
      </div>
    </Gate>
  );
}

export default function ServicesScreen() {
  return (
    <MonitoringScreen>
      <Services />
    </MonitoringScreen>
  );
}
