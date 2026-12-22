import { useMutation, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Bell, BellOff, Plus, Send, TriangleAlert } from "lucide-react";
import { type MessageDescriptor, useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { useResourceChanges } from "@/app/screens/resources/actions";
import { useResourceList } from "@/app/screens/resources/queries";
import { docsURL } from "@/app/topbar";
import { Button } from "@/design/components/ui/button";
import { Alert, Badge } from "@/design/components/ui/display";
import { EmptyState, ErrorState, StatusDot } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import {
  type AlertRuleSpec,
  type AlertRuleStatus,
  dismissWarning,
  kindNames,
  monitoringKey,
  typed,
  useAlerts,
  useKind,
  useWarnings,
  type Warning,
} from "./api";
import { m } from "./ids";
import { base, Gate, MonitoringScreen, ScreenHeader, Section, SeverityBadge } from "./parts";
import { alertReasonText, warningText } from "./texts";

const conditionMessages: Record<string, MessageDescriptor> = {
  metric: m("monitoring.alerts.condition.metric"),
  check: m("monitoring.alerts.condition.check"),
  service: m("monitoring.alerts.condition.service"),
  warning: m("monitoring.alerts.condition.warning"),
  event: m("monitoring.alerts.condition.event"),
  security: m("monitoring.alerts.condition.security"),
};

/**
 * An early warning, with its forecast when it has one. A warning of kernel
 * errors links to how to test the memory, and can be dismissed.
 */
function WarningItem({ warning }: { warning: Warning }) {
  const intl = useIntl();
  const f = useFormat();
  const api = useApi();
  const allowed = usePermission();
  const queryClient = useQueryClient();
  const dismiss = useMutation({
    mutationFn: () => dismissWarning(api, warning.id),
    onSuccess: () => void queryClient.invalidateQueries({ queryKey: monitoringKey }),
  });
  const kernel = warning.kind === "kernel_error";
  const dismissed =
    warning.cleared !== undefined &&
    warning.dismissed !== undefined &&
    new Date(warning.dismissed).getTime() === new Date(warning.cleared).getTime();
  const tone = warning.cleared
    ? "success"
    : warning.severity === "error" || warning.severity === "critical"
      ? "danger"
      : "warning";
  const text = warningText(intl, f, warning);
  return (
    <Alert
      tone={tone}
      title={text.title}
      actions={
        kernel ? (
          <div className="flex flex-wrap gap-2">
            <Button asChild size="sm" variant="outline">
              <a
                href={`${docsURL}modules/monitoring/#test-the-memory`}
                target="_blank"
                rel="noreferrer"
              >
                {intl.formatMessage(m("monitoring.warnings.memoryTest"))}
              </a>
            </Button>
            {!warning.cleared && allowed("monitoring.settings.update") ? (
              <Button
                size="sm"
                variant="outline"
                onClick={() => dismiss.mutate()}
                busy={dismiss.isPending}
              >
                {intl.formatMessage(m("monitoring.warnings.dismiss"))}
              </Button>
            ) : null}
          </div>
        ) : null
      }
    >
      <p>{text.message}</p>
      {dismiss.error ? (
        <p className="mt-1 text-xs">
          {intl.formatMessage(m("monitoring.warnings.dismissFailed"), {
            error: dismiss.error.message,
          })}
        </p>
      ) : null}
      <p className="mt-1 text-muted-foreground text-xs">
        {warning.cleared
          ? intl.formatMessage(
              dismissed ? m("monitoring.warnings.dismissed") : m("monitoring.warnings.cleared"),
              { when: f.relative(new Date(warning.cleared)) },
            )
          : intl.formatMessage(m("monitoring.warnings.since"), {
              when: f.relative(new Date(warning.since)),
            })}
        {warning.forecast
          ? ` ${intl.formatMessage(m("monitoring.warnings.forecast"), {
              when: f.dateTime(new Date(warning.forecast.fullAt)),
              perDay: f.bytes(warning.forecast.perDay, { binary: true }),
              confidence: f.percent(warning.forecast.confidence, 0),
            })}`
          : ""}
      </p>
    </Alert>
  );
}

/** The alert rules, with where each stands. */
function Rules() {
  const intl = useIntl();
  const f = useFormat();
  const allowed = usePermission();
  const { kind } = useKind(kindNames.alertRule);
  const list = useResourceList(kind);
  const changes = useResourceChanges();
  const rules = (list.data?.items ?? [])
    .filter((r) => !r.deletedAt)
    .map((r) => typed<AlertRuleSpec, AlertRuleStatus>(r))
    .sort((a, b) => a.spec.name.localeCompare(b.spec.name));
  const test = kind?.actions?.find((a) => a.name === "test");
  const mayCreate = allowed("monitoring.alert_rule.create");
  return (
    <Section
      title={intl.formatMessage(m("monitoring.alerts.rules"))}
      description={intl.formatMessage(m("monitoring.alerts.rulesHelp"))}
      actions={
        mayCreate && rules.length > 0 ? (
          <Button asChild>
            <Link to={`${base}/alert-rules/new`}>
              <Plus aria-hidden="true" />
              {intl.formatMessage(m("monitoring.alerts.new"))}
            </Link>
          </Button>
        ) : null
      }
    >
      {changes.dialog}
      {list.error ? (
        <ErrorState
          title={intl.formatMessage(m("monitoring.alerts.rulesFailed"))}
          error={list.error}
          onRetry={() => void list.refetch()}
        />
      ) : rules.length === 0 ? (
        <EmptyState
          icon={Bell}
          title={intl.formatMessage(m("monitoring.alerts.empty"))}
          description={intl.formatMessage(m("monitoring.alerts.emptyHelp"))}
          action={
            mayCreate ? (
              <Button asChild>
                <Link to={`${base}/alert-rules/new`}>
                  {intl.formatMessage(m("monitoring.alerts.new"))}
                </Link>
              </Button>
            ) : null
          }
        />
      ) : (
        <Table aria-label={intl.formatMessage(m("monitoring.alerts.rules"))}>
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m("monitoring.alerts.name"))}</TableHead>
              <TableHead>{intl.formatMessage(m("monitoring.alerts.when"))}</TableHead>
              <TableHead>{intl.formatMessage(m("monitoring.alerts.severity"))}</TableHead>
              <TableHead>{intl.formatMessage(m("monitoring.alerts.state"))}</TableHead>
              <TableHead>
                <span className="sr-only">
                  {intl.formatMessage(m("monitoring.checks.actions"))}
                </span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {rules.map((r) => {
              const condition = conditionMessages[r.spec.condition.type];
              return (
                <TableRow key={r.id}>
                  <TableCell>
                    <Link
                      to={`${base}/alert-rules/${r.id}`}
                      className="font-medium hover:underline focus-visible:focus-ring"
                    >
                      {r.spec.name}
                    </Link>
                  </TableCell>
                  <TableCell className="text-sm">
                    {condition ? intl.formatMessage(condition) : r.spec.condition.type}
                  </TableCell>
                  <TableCell>
                    <SeverityBadge severity={r.spec.severity || "warning"} />
                  </TableCell>
                  <TableCell>
                    {r.spec.disabled ? (
                      <StatusDot
                        status="off"
                        label={intl.formatMessage(m("monitoring.alerts.off"))}
                      />
                    ) : r.status?.firing ? (
                      <StatusDot
                        status="error"
                        label={intl.formatMessage(m("monitoring.alerts.firingSince"), {
                          when: r.status.since ? f.relative(new Date(r.status.since)) : "",
                        })}
                      />
                    ) : (
                      <StatusDot
                        status="ok"
                        label={intl.formatMessage(m("monitoring.alerts.quiet"))}
                      />
                    )}
                  </TableCell>
                  <TableCell className="text-end">
                    {kind &&
                    test &&
                    (r.spec.channels ?? []).length > 0 &&
                    allowed("monitoring.alert_rule.test") ? (
                      <Button
                        aria-haspopup="dialog"
                        size="sm"
                        variant="outline"
                        onClick={() =>
                          changes.launch({ kind, resources: [r.resource], action: test })
                        }
                      >
                        <Send aria-hidden="true" />
                        {intl.formatMessage(m("monitoring.alerts.test"))}
                      </Button>
                    ) : null}
                  </TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
      )}
    </Section>
  );
}

function Alerts() {
  const intl = useIntl();
  const f = useFormat();
  const alerts = useAlerts(30);
  const warnings = useWarnings();
  const { kind } = useKind(kindNames.alertRule);
  const rules = useResourceList(kind);
  const firing = alerts.data?.firing ?? [];
  const history = alerts.data?.history ?? [];
  const holding = (warnings.data ?? []).filter((w) => !w.cleared);
  const cleared = (warnings.data ?? []).filter((w) => w.cleared);
  const names = new Map(
    (rules.data?.items ?? []).map((r) => [
      r.id,
      typed<AlertRuleSpec, AlertRuleStatus>(r).spec.name,
    ]),
  );
  return (
    <Gate
      pending={alerts.isPending || warnings.isPending}
      error={alerts.error ?? warnings.error}
      failed={intl.formatMessage(m("monitoring.alerts.failed"))}
      onRetry={() => {
        void alerts.refetch();
        void warnings.refetch();
      }}
    >
      <div className="mx-auto flex max-w-6xl flex-col gap-6">
        <ScreenHeader
          title={intl.formatMessage(m("monitoring.alerts.title"))}
          description={intl.formatMessage(m("monitoring.alerts.description"))}
        />
        <Section title={intl.formatMessage(m("monitoring.alerts.firing"))}>
          {firing.length === 0 ? (
            <Alert tone="success" title={intl.formatMessage(m("monitoring.alerts.noneFiring"))} />
          ) : (
            <ul className="flex flex-col gap-2">
              {firing.map((a) => (
                <li key={a.rule}>
                  <Alert
                    tone={
                      a.severity === "error" || a.severity === "critical" ? "danger" : "warning"
                    }
                    title={a.name}
                    actions={
                      <Button asChild size="sm" variant="outline">
                        <Link to={`${base}/alert-rules/${a.rule}`}>
                          {intl.formatMessage(m("monitoring.alerts.openRule"))}
                        </Link>
                      </Button>
                    }
                  >
                    <p>{alertReasonText(intl, f, a.reason, a.value, a.detail)}</p>
                    <p className="mt-1 flex flex-wrap items-center gap-2 text-muted-foreground text-xs">
                      {a.since
                        ? intl.formatMessage(m("monitoring.alerts.firingSince"), {
                            when: f.relative(new Date(a.since)),
                          })
                        : null}
                      {a.held ? (
                        <Badge variant="outline">
                          <BellOff aria-hidden="true" />
                          {intl.formatMessage(m("monitoring.alerts.held"))}
                        </Badge>
                      ) : null}
                    </p>
                  </Alert>
                </li>
              ))}
            </ul>
          )}
        </Section>

        <Section
          title={intl.formatMessage(m("monitoring.warnings.title"))}
          description={intl.formatMessage(m("monitoring.warnings.description"))}
        >
          {holding.length === 0 && cleared.length === 0 ? (
            <EmptyState
              icon={TriangleAlert}
              title={intl.formatMessage(m("monitoring.warnings.empty"))}
            />
          ) : (
            <ul className="flex flex-col gap-2">
              {[...holding, ...cleared].map((w) => (
                <li key={`${w.id}-${w.since}`}>
                  <WarningItem warning={w} />
                </li>
              ))}
            </ul>
          )}
        </Section>

        <Rules />

        <Section title={intl.formatMessage(m("monitoring.alerts.history"))}>
          {history.length === 0 ? (
            <EmptyState
              icon={Bell}
              title={intl.formatMessage(m("monitoring.alerts.historyEmpty"))}
            />
          ) : (
            <Table aria-label={intl.formatMessage(m("monitoring.alerts.history"))}>
              <TableHeader>
                <TableRow>
                  <TableHead>{intl.formatMessage(m("monitoring.alerts.fired"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("monitoring.alerts.name"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("monitoring.alerts.severity"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("monitoring.alerts.detail"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("monitoring.alerts.resolved"))}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {history.map((h) => (
                  <TableRow key={h.id}>
                    <TableCell className="whitespace-nowrap text-sm tabular-nums">
                      <time dateTime={h.fired}>{f.dateTime(new Date(h.fired))}</time>
                    </TableCell>
                    <TableCell>
                      <Link
                        to={`${base}/alert-rules/${h.rule}`}
                        className="hover:underline focus-visible:focus-ring"
                      >
                        {names.get(h.rule) ?? h.rule}
                      </Link>
                    </TableCell>
                    <TableCell>
                      <SeverityBadge severity={h.severity} />
                    </TableCell>
                    <TableCell className="text-sm">
                      {alertReasonText(intl, f, h.reason, h.value, h.detail)}
                    </TableCell>
                    <TableCell className="whitespace-nowrap text-sm">
                      {h.resolved ? (
                        <time dateTime={h.resolved}>{f.dateTime(new Date(h.resolved))}</time>
                      ) : (
                        <Badge variant="danger">
                          {intl.formatMessage(m("monitoring.alerts.stillFiring"))}
                        </Badge>
                      )}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </Section>
      </div>
    </Gate>
  );
}

export default function AlertsScreen() {
  return (
    <MonitoringScreen>
      <Alerts />
    </MonitoringScreen>
  );
}
