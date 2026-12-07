import { useMutation, useQueryClient } from "@tanstack/react-query";
import { PackageCheck, RefreshCw, ShieldAlert, ShieldCheck } from "lucide-react";
import { useState } from "react";
import { type MessageDescriptor, useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import { Alert, Badge } from "@/design/components/ui/display";
import { EmptyState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { joinDetails } from "@/design/words";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import { withKeys } from "@/lib/utils";
import { checkSecurity, monitoringKey, type SecurityCheck, useSecurity } from "./api";
import { m } from "./ids";
import { forbidden, Gate, MonitoringScreen, ScreenHeader, Section, SeverityBadge } from "./parts";

const eventKinds: Record<string, MessageDescriptor> = {
  sign_in: m("monitoring.security.kind.sign_in"),
  lockout: m("monitoring.security.kind.lockout"),
  ban: m("monitoring.security.kind.ban"),
  ssh: m("monitoring.security.kind.ssh"),
  firewall: m("monitoring.security.kind.firewall"),
  waf: m("monitoring.security.kind.waf"),
  malware: m("monitoring.security.kind.malware"),
  alert: m("monitoring.security.kind.alert"),
};

function Security() {
  const intl = useIntl();
  const f = useFormat();
  const api = useApi();
  const allowed = usePermission();
  const queryClient = useQueryClient();
  const report = useSecurity(7);
  const [found, setFound] = useState<SecurityCheck | null>(null);
  const check = useMutation({
    mutationFn: () => checkSecurity(api),
    onSuccess: (result) => {
      setFound(result);
      void queryClient.invalidateQueries({ queryKey: monitoringKey });
    },
  });
  const r = report.data;
  const updates = r?.updates ?? [];
  const security = updates.filter((u) => u.security);
  const vulns = r?.vulnerabilities ?? [];
  const runtimes = r?.runtimes ?? [];
  const events = r?.events ?? [];
  if (forbidden(report.error)) {
    return (
      <div className="mx-auto max-w-3xl">
        <EmptyState
          icon={ShieldAlert}
          title={intl.formatMessage(m("monitoring.security.forbidden"))}
          description={intl.formatMessage(m("monitoring.security.forbiddenHelp"))}
        />
      </div>
    );
  }
  return (
    <Gate
      pending={report.isPending}
      error={report.error}
      failed={intl.formatMessage(m("monitoring.security.failed"))}
      onRetry={() => void report.refetch()}
    >
      <div className="mx-auto flex max-w-6xl flex-col gap-6">
        <ScreenHeader
          title={intl.formatMessage(m("monitoring.security.title"))}
          description={intl.formatMessage(m("monitoring.security.description"))}
          actions={
            allowed("monitoring.server.read") && !(r?.updatesOff && r?.vulnerabilitiesOff) ? (
              <Button variant="outline" onClick={() => check.mutate()} busy={check.isPending}>
                <RefreshCw aria-hidden="true" />
                {intl.formatMessage(m("monitoring.security.check"))}
              </Button>
            ) : null
          }
        />
        {check.error ? (
          <Alert tone="danger" title={intl.formatMessage(m("monitoring.security.checkFailed"))}>
            {check.error.message}
          </Alert>
        ) : found ? (
          <Alert
            tone={found.error ? "warning" : "success"}
            title={intl.formatMessage(m("monitoring.security.checked"))}
          >
            {intl.formatMessage(
              found.updatesOff
                ? m("monitoring.security.checkedVulnerabilities")
                : found.vulnerabilitiesOff
                  ? m("monitoring.security.checkedUpdates")
                  : m("monitoring.security.checkedSummary"),
              {
                updates: found.updates,
                security: found.securityUpdates,
                vulnerabilities: found.vulnerabilities,
              },
            )}
            {found.error ? <p className="mt-1">{found.error}</p> : null}
          </Alert>
        ) : null}

        <Section
          title={intl.formatMessage(m("monitoring.security.updates"))}
          description={
            r?.updatesOff
              ? intl.formatMessage(m("monitoring.security.updatesOff"))
              : r?.updatesChecked
                ? intl.formatMessage(m("monitoring.security.updatesChecked"), {
                    when: f.relative(new Date(r.updatesChecked)),
                  })
                : intl.formatMessage(m("monitoring.security.notChecked"))
          }
        >
          {updates.length === 0 ? (
            <EmptyState
              icon={PackageCheck}
              title={intl.formatMessage(m("monitoring.security.noUpdates"))}
            />
          ) : (
            <>
              {security.length > 0 ? (
                <Alert
                  tone="warning"
                  title={intl.formatMessage(m("monitoring.security.securityWaiting"), {
                    count: security.length,
                  })}
                >
                  {intl.formatMessage(m("monitoring.security.securityWaitingHelp"))}
                </Alert>
              ) : null}
              <Table aria-label={intl.formatMessage(m("monitoring.security.updates"))}>
                <TableHeader>
                  <TableRow>
                    <TableHead>{intl.formatMessage(m("monitoring.security.package"))}</TableHead>
                    <TableHead>{intl.formatMessage(m("monitoring.security.installed"))}</TableHead>
                    <TableHead>{intl.formatMessage(m("monitoring.security.candidate"))}</TableHead>
                    <TableHead>{intl.formatMessage(m("monitoring.security.waiting"))}</TableHead>
                  </TableRow>
                </TableHeader>
                <TableBody>
                  {updates.map((u) => (
                    <TableRow key={u.name}>
                      <TableCell>
                        <span className="flex flex-wrap items-center gap-2">
                          <span className="font-mono text-sm">{u.name}</span>
                          {u.security ? (
                            <Badge variant="warning">
                              {intl.formatMessage(m("monitoring.security.securityBadge"))}
                            </Badge>
                          ) : null}
                        </span>
                      </TableCell>
                      <TableCell className="font-mono text-xs">{u.installed}</TableCell>
                      <TableCell className="font-mono text-xs">{u.candidate}</TableCell>
                      <TableCell className="text-sm">
                        <time dateTime={u.seen}>{f.relative(new Date(u.seen))}</time>
                      </TableCell>
                    </TableRow>
                  ))}
                </TableBody>
              </Table>
            </>
          )}
        </Section>

        <Section
          title={intl.formatMessage(m("monitoring.security.vulnerabilities"))}
          description={
            r?.vulnerabilitiesOff
              ? intl.formatMessage(m("monitoring.security.vulnerabilitiesOff"))
              : r?.vulnerabilitiesChecked
                ? intl.formatMessage(m("monitoring.security.vulnerabilitiesChecked"), {
                    when: f.relative(new Date(r.vulnerabilitiesChecked)),
                  })
                : intl.formatMessage(m("monitoring.security.notChecked"))
          }
        >
          {r?.vulnerabilitiesError && !r.vulnerabilitiesOff ? (
            <Alert tone="warning" title={intl.formatMessage(m("monitoring.security.osvFailed"))}>
              {r.vulnerabilitiesError}
            </Alert>
          ) : null}
          {vulns.length === 0 ? (
            <EmptyState
              icon={ShieldCheck}
              title={intl.formatMessage(m("monitoring.security.noVulnerabilities"))}
            />
          ) : (
            <Table aria-label={intl.formatMessage(m("monitoring.security.vulnerabilities"))}>
              <TableHeader>
                <TableRow>
                  <TableHead>
                    {intl.formatMessage(m("monitoring.security.vulnerability"))}
                  </TableHead>
                  <TableHead>{intl.formatMessage(m("monitoring.security.runtime"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("monitoring.security.severity"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("monitoring.security.fixed"))}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {vulns.map((v) => (
                  <TableRow key={`${v.id}-${v.runtime}`}>
                    <TableCell>
                      <div className="flex flex-col gap-0.5">
                        <a
                          href={`https://osv.dev/vulnerability/${encodeURIComponent(v.id)}`}
                          target="_blank"
                          rel="noreferrer"
                          className="font-mono text-sm hover:underline focus-visible:focus-ring"
                        >
                          {v.id}
                        </a>
                        {v.summary ? (
                          <span className="text-muted-foreground text-xs">{v.summary}</span>
                        ) : null}
                      </div>
                    </TableCell>
                    <TableCell className="text-sm">
                      {v.runtime}{" "}
                      <span className="font-mono text-muted-foreground text-xs">{v.version}</span>
                    </TableCell>
                    <TableCell className="text-sm">{v.severity}</TableCell>
                    <TableCell className="font-mono text-xs">{v.fixed}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
          {runtimes.some((rt) => rt.reason) ? (
            <div className="flex flex-col gap-1 text-muted-foreground text-sm">
              <p>{intl.formatMessage(m("monitoring.security.notAsked"))}</p>
              <ul className="list-disc ps-5">
                {runtimes
                  .filter((rt) => rt.reason)
                  .map((rt) => (
                    <li key={rt.ref}>
                      {intl.formatMessage(m("monitoring.security.notAskedOne"), {
                        runtime: rt.ref,
                        reason: rt.reason,
                      })}
                    </li>
                  ))}
              </ul>
            </div>
          ) : null}
        </Section>

        <Section
          title={intl.formatMessage(m("monitoring.security.events"))}
          description={intl.formatMessage(m("monitoring.security.eventsHelp"))}
        >
          {events.length === 0 ? (
            <EmptyState
              icon={ShieldCheck}
              title={intl.formatMessage(m("monitoring.security.noEvents"))}
            />
          ) : (
            <ol className="flex flex-col divide-y divide-border rounded-lg border border-border">
              {withKeys(events, (e) => `${e.time}|${e.kind}|${e.message}`).map(([key, e]) => {
                const kind = eventKinds[e.kind];
                return (
                  <li key={key} className="flex flex-wrap items-start gap-3 px-4 py-3">
                    <time
                      dateTime={e.time}
                      className="w-40 shrink-0 text-muted-foreground text-sm tabular-nums"
                    >
                      {f.dateTime(new Date(e.time))}
                    </time>
                    <SeverityBadge severity={e.severity} />
                    <div className="flex min-w-0 flex-1 flex-col gap-0.5">
                      <span className="text-sm">{e.message}</span>
                      <span className="text-muted-foreground text-xs">
                        {joinDetails(intl, [
                          kind ? intl.formatMessage(kind) : e.kind,
                          e.source,
                          e.count &&
                            e.count > 1 &&
                            intl.formatMessage(m("monitoring.security.times"), { count: e.count }),
                        ])}
                      </span>
                    </div>
                  </li>
                );
              })}
            </ol>
          )}
        </Section>
      </div>
    </Gate>
  );
}

export default function SecurityScreen() {
  return (
    <MonitoringScreen>
      <Security />
    </MonitoringScreen>
  );
}
