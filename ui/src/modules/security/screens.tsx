import { Link, useRouterState } from "@tanstack/react-router";
import { ShieldAlert, ShieldCheck } from "lucide-react";
import type { ReactNode } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { usePageTitle } from "@/app/page-title";
import { ScreenMessages } from "@/app/screens/catalog";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { ConfirmDialog } from "@/design/components/ui/confirm-dialog";
import { Badge } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState, StatTile } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { toast } from "@/design/components/ui/toaster";
import { errorMessage } from "@/lib/errors";
import { useFormat } from "@/lib/format";
import {
  base,
  type Finding,
  useEngines,
  useFindings,
  useIntegrityReport,
  useQuarantine,
  useRuns,
  useSecurityActions,
} from "./api";
import { SecurityMessages } from "./catalog";
import { m } from "./ids";

/** A screen of the module, with the panel's screens' words and the module's own. */
function SecurityScreen({ children }: { children: ReactNode }) {
  return (
    <ScreenMessages>
      <SecurityMessages>
        <div className="flex flex-col gap-6">
          <Sections />
          {children}
        </div>
      </SecurityMessages>
    </ScreenMessages>
  );
}

/** The module's screens, as links between them. */
function Sections() {
  const intl = useIntl();
  const can = usePermission();
  const path = useRouterState({ select: (s) => s.location.pathname });
  const sections = [
    { to: base, label: m("security.section.overview"), show: true },
    { to: `${base}/findings`, label: m("security.section.findings"), show: true },
    { to: `${base}/quarantine`, label: m("security.section.quarantine"), show: true },
    { to: `${base}/scans`, label: m("security.section.scans"), show: true },
    {
      to: `${base}/changes`,
      label: m("security.section.integrity"),
      show: can("security.integrity.read"),
    },
  ];
  return (
    <nav aria-label={intl.formatMessage(m("security.sections"))} className="flex flex-wrap gap-2">
      {sections
        .filter((s) => s.show)
        .map((s) => (
          <Link
            key={s.to}
            to={s.to}
            aria-current={path === s.to ? "page" : undefined}
            className="rounded-md px-3 py-1.5 text-sm hover:bg-muted focus-visible:focus-ring aria-[current=page]:bg-muted aria-[current=page]:font-medium"
          >
            {intl.formatMessage(s.label)}
          </Link>
        ))}
    </nav>
  );
}

function Header({
  title,
  description,
  actions,
}: {
  title: string;
  description?: string;
  actions?: ReactNode;
}) {
  usePageTitle(title);
  return (
    <div className="flex flex-wrap items-start justify-between gap-3">
      <div className="flex min-w-0 flex-col gap-1">
        <h1 className="font-semibold text-2xl">{title}</h1>
        {description ? <p className="text-muted-foreground">{description}</p> : null}
      </div>
      {actions ? <div className="flex flex-wrap gap-2">{actions}</div> : null}
    </div>
  );
}

function Loading() {
  return <Skeleton className="h-40 w-full" />;
}

const severityVariant = { critical: "danger", high: "warning", medium: "info" } as const;

function SeverityBadge({ severity }: { severity: Finding["severity"] }) {
  const intl = useIntl();
  return (
    <Badge variant={severityVariant[severity]}>
      {intl.formatMessage(m("security.severity"), { severity })}
    </Badge>
  );
}

function Overview() {
  const intl = useIntl();
  const f = useFormat();
  const can = usePermission();
  const open = useFindings("open");
  const quarantine = useQuarantine();
  const runs = useRuns();
  const engines = useEngines(can("security.finding.read"));
  const integrity = useIntegrityReport(can("security.integrity.read"));
  const actions = useSecurityActions();
  const check = integrity.data?.check;
  const differs = check ? check.changed + check.added + check.removed : 0;
  const clam = engines.data?.clamav;
  return (
    <>
      <Header
        title={intl.formatMessage(m("security.name"))}
        description={intl.formatMessage(m("security.overview.description"))}
        actions={
          <Button asChild>
            <Link to={`${base}/scans`}>{intl.formatMessage(m("security.overview.scans"))}</Link>
          </Button>
        }
      />
      <div className="grid gap-4 sm:grid-cols-3">
        <StatTile
          label={intl.formatMessage(m("security.overview.open"))}
          value={open.data ? String(open.data.items?.length ?? 0) : "—"}
          icon={ShieldAlert}
        />
        <StatTile
          label={intl.formatMessage(m("security.overview.quarantined"))}
          value={quarantine.data ? String(quarantine.data.items?.length ?? 0) : "—"}
          icon={ShieldCheck}
        />
        <StatTile
          label={intl.formatMessage(m("security.overview.integrity"))}
          value={integrity.data?.baseline ? String(differs) : "—"}
        />
      </div>
      <Card>
        <CardHeader>
          <CardTitle>{intl.formatMessage(m("security.overview.runs"))}</CardTitle>
        </CardHeader>
        <CardContent>
          {runs.isPending ? (
            <Loading />
          ) : runs.isError ? (
            <ErrorState
              title={intl.formatMessage(m("security.loadFailed"))}
              error={errorMessage(intl, runs.error)}
              onRetry={() => runs.refetch()}
            />
          ) : (runs.data.items ?? []).length === 0 ? (
            <EmptyState
              icon={ShieldCheck}
              title={intl.formatMessage(m("security.runs.empty"))}
              description={intl.formatMessage(m("security.runs.emptyHint"))}
            />
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>{intl.formatMessage(m("security.runs.started"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("security.runs.trigger"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("security.runs.files"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("security.runs.outcome"))}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {(runs.data.items ?? []).map((r) => (
                  <TableRow key={r.run}>
                    <TableCell>{f.dateTime(new Date(r.started))}</TableCell>
                    <TableCell>
                      {intl.formatMessage(m("security.runs.triggerName"), { trigger: r.trigger })}
                    </TableCell>
                    <TableCell className="tabular-nums">{r.files}</TableCell>
                    <TableCell>
                      <Badge
                        variant={
                          r.outcome === "ok"
                            ? "success"
                            : r.outcome === "found"
                              ? "danger"
                              : "warning"
                        }
                      >
                        {intl.formatMessage(m("security.runs.outcomeName"), {
                          outcome: r.outcome,
                          found: r.found,
                        })}
                      </Badge>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </CardContent>
      </Card>
      {can("security.finding.read") ? (
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("security.engines.title"))}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-3 text-sm">
            <p>
              {intl.formatMessage(m("security.engines.rules"), {
                count: engines.data?.rules?.length ?? 0,
              })}
            </p>
            {clam ? (
              <div className="flex flex-wrap items-center gap-3">
                <span>
                  {intl.formatMessage(m("security.engines.clamav"), {
                    version: clam.version ?? "",
                    signatures: clam.signatures ?? "",
                    updated: clam.updated ? f.dateTime(new Date(clam.updated)) : "—",
                  })}
                </span>
                {can("security.signatures.update") ? (
                  <Button
                    variant="outline"
                    size="sm"
                    disabled={actions.signatures.isPending}
                    onClick={() =>
                      actions.signatures.mutate(undefined, {
                        onSuccess: () =>
                          toast.success(intl.formatMessage(m("security.engines.updating"))),
                        onError: (e) => toast.error(errorMessage(intl, e)),
                      })
                    }
                  >
                    {intl.formatMessage(m("security.engines.update"))}
                  </Button>
                ) : null}
              </div>
            ) : (
              <p className="text-muted-foreground">
                {intl.formatMessage(m("security.engines.noClamav"))}
              </p>
            )}
          </CardContent>
        </Card>
      ) : null}
    </>
  );
}

function Findings() {
  const intl = useIntl();
  const f = useFormat();
  const can = usePermission();
  const findings = useFindings();
  const actions = useSecurityActions();
  const act = (p: Promise<unknown>, done: string) =>
    p.then(
      () => toast.success(done),
      (e) => toast.error(errorMessage(intl, e)),
    );
  const manage = can("security.finding.manage");
  return (
    <>
      <Header
        title={intl.formatMessage(m("security.section.findings"))}
        description={intl.formatMessage(m("security.findings.description"))}
      />
      {findings.isPending ? (
        <Loading />
      ) : findings.isError ? (
        <ErrorState
          title={intl.formatMessage(m("security.loadFailed"))}
          error={errorMessage(intl, findings.error)}
          onRetry={() => findings.refetch()}
        />
      ) : (findings.data.items ?? []).length === 0 ? (
        <EmptyState icon={ShieldCheck} title={intl.formatMessage(m("security.findings.empty"))} />
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m("security.findings.file"))}</TableHead>
              <TableHead>{intl.formatMessage(m("security.findings.what"))}</TableHead>
              <TableHead>{intl.formatMessage(m("security.findings.seen"))}</TableHead>
              <TableHead>{intl.formatMessage(m("security.findings.state"))}</TableHead>
              {manage ? (
                <TableHead className="sr-only">
                  {intl.formatMessage(m("security.actions"))}
                </TableHead>
              ) : null}
            </TableRow>
          </TableHeader>
          <TableBody>
            {(findings.data.items ?? []).map((x) => (
              <TableRow key={x.id}>
                <TableCell className="max-w-80 break-all font-mono text-xs">{x.path}</TableCell>
                <TableCell>
                  <div className="flex flex-wrap items-center gap-2">
                    <SeverityBadge severity={x.severity} />
                    <span>{x.title}</span>
                  </div>
                </TableCell>
                <TableCell>{f.dateTime(new Date(x.lastSeen))}</TableCell>
                <TableCell>
                  {intl.formatMessage(m("security.findings.stateName"), { state: x.state })}
                </TableCell>
                {manage ? (
                  <TableCell>
                    <div className="flex flex-wrap justify-end gap-2">
                      {x.state === "open" ? (
                        <>
                          <Button
                            size="sm"
                            onClick={() =>
                              act(
                                actions.quarantine.mutateAsync(x.id),
                                intl.formatMessage(m("security.findings.quarantined")),
                              )
                            }
                          >
                            {intl.formatMessage(m("security.findings.quarantine"))}
                          </Button>
                          <Button
                            size="sm"
                            variant="outline"
                            onClick={() =>
                              act(
                                actions.setState.mutateAsync({ id: x.id, state: "ignored" }),
                                intl.formatMessage(m("security.findings.ignored")),
                              )
                            }
                          >
                            {intl.formatMessage(m("security.findings.ignore"))}
                          </Button>
                          <Button
                            size="sm"
                            variant="ghost"
                            onClick={() =>
                              act(
                                actions.setState.mutateAsync({ id: x.id, state: "resolved" }),
                                intl.formatMessage(m("security.findings.resolved")),
                              )
                            }
                          >
                            {intl.formatMessage(m("security.findings.resolve"))}
                          </Button>
                        </>
                      ) : x.state === "ignored" || x.state === "resolved" ? (
                        <Button
                          size="sm"
                          variant="ghost"
                          onClick={() =>
                            act(
                              actions.setState.mutateAsync({ id: x.id, state: "open" }),
                              intl.formatMessage(m("security.findings.reopened")),
                            )
                          }
                        >
                          {intl.formatMessage(m("security.findings.reopen"))}
                        </Button>
                      ) : null}
                    </div>
                  </TableCell>
                ) : null}
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
    </>
  );
}

function Quarantine() {
  const intl = useIntl();
  const f = useFormat();
  const can = usePermission();
  const files = useQuarantine();
  const actions = useSecurityActions();
  const manage = can("security.quarantine.manage");
  return (
    <>
      <Header
        title={intl.formatMessage(m("security.section.quarantine"))}
        description={intl.formatMessage(m("security.quarantine.description"))}
      />
      {files.isPending ? (
        <Loading />
      ) : files.isError ? (
        <ErrorState
          title={intl.formatMessage(m("security.loadFailed"))}
          error={errorMessage(intl, files.error)}
          onRetry={() => files.refetch()}
        />
      ) : (files.data.items ?? []).length === 0 ? (
        <EmptyState icon={ShieldCheck} title={intl.formatMessage(m("security.quarantine.empty"))} />
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m("security.findings.file"))}</TableHead>
              <TableHead>{intl.formatMessage(m("security.quarantine.reason"))}</TableHead>
              <TableHead>{intl.formatMessage(m("security.quarantine.size"))}</TableHead>
              <TableHead>{intl.formatMessage(m("security.quarantine.expires"))}</TableHead>
              {manage ? (
                <TableHead className="sr-only">
                  {intl.formatMessage(m("security.actions"))}
                </TableHead>
              ) : null}
            </TableRow>
          </TableHeader>
          <TableBody>
            {(files.data.items ?? []).map((q) => (
              <TableRow key={q.id}>
                <TableCell className="max-w-80 break-all font-mono text-xs">{q.path}</TableCell>
                <TableCell>{q.reason}</TableCell>
                <TableCell className="tabular-nums">{f.bytes(q.size)}</TableCell>
                <TableCell>{f.date(new Date(q.expires))}</TableCell>
                {manage ? (
                  <TableCell>
                    <div className="flex flex-wrap justify-end gap-2">
                      <ConfirmDialog
                        trigger={
                          <Button size="sm" variant="outline">
                            {intl.formatMessage(m("security.quarantine.restore"))}
                          </Button>
                        }
                        destructive={false}
                        title={intl.formatMessage(m("security.quarantine.restoreTitle"), {
                          path: q.path,
                        })}
                        description={intl.formatMessage(
                          m("security.quarantine.restoreDescription"),
                        )}
                        confirmLabel={intl.formatMessage(m("security.quarantine.restore"))}
                        busy={actions.restore.isPending}
                        onConfirm={() =>
                          actions.restore.mutateAsync({ id: q.id }).then(
                            () => {
                              toast.success(intl.formatMessage(m("security.quarantine.restored")));
                            },
                            (e) => {
                              toast.error(errorMessage(intl, e));
                            },
                          )
                        }
                      />
                      <ConfirmDialog
                        trigger={
                          <Button size="sm" variant="destructive">
                            {intl.formatMessage(m("security.quarantine.delete"))}
                          </Button>
                        }
                        title={intl.formatMessage(m("security.quarantine.deleteTitle"), {
                          path: q.path,
                        })}
                        description={intl.formatMessage(m("security.quarantine.deleteDescription"))}
                        confirmLabel={intl.formatMessage(m("security.quarantine.delete"))}
                        busy={actions.purge.isPending}
                        onConfirm={() =>
                          actions.purge.mutateAsync(q.id).then(
                            () => {
                              toast.success(intl.formatMessage(m("security.quarantine.deleted")));
                            },
                            (e) => {
                              toast.error(errorMessage(intl, e));
                            },
                          )
                        }
                      />
                    </div>
                  </TableCell>
                ) : null}
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
    </>
  );
}

function Integrity() {
  const intl = useIntl();
  const f = useFormat();
  const report = useIntegrityReport(true);
  return (
    <>
      <Header
        title={intl.formatMessage(m("security.section.integrity"))}
        description={intl.formatMessage(m("security.integrity.description"))}
        actions={
          <Button asChild variant="outline">
            <Link to={`${base}/integrity`}>
              {intl.formatMessage(m("security.integrity.settings"))}
            </Link>
          </Button>
        }
      />
      {report.isPending ? (
        <Loading />
      ) : report.isError ? (
        <ErrorState
          title={intl.formatMessage(m("security.loadFailed"))}
          error={errorMessage(intl, report.error)}
          onRetry={() => report.refetch()}
        />
      ) : !report.data.baseline ? (
        <EmptyState
          icon={ShieldCheck}
          title={intl.formatMessage(m("security.integrity.none"))}
          description={intl.formatMessage(m("security.integrity.noneHint"))}
        />
      ) : (
        <div className="flex flex-col gap-4">
          <p className="text-sm">
            {intl.formatMessage(m("security.integrity.baseline"), {
              files: report.data.baseline.files,
              taken: f.dateTime(new Date(report.data.baseline.taken)),
            })}
          </p>
          {report.data.check && (report.data.check.changes ?? []).length > 0 ? (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>{intl.formatMessage(m("security.findings.file"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("security.integrity.change"))}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {(report.data.check.changes ?? []).map((c) => (
                  <TableRow key={c.path}>
                    <TableCell className="break-all font-mono text-xs">{c.path}</TableCell>
                    <TableCell>
                      {intl.formatMessage(m("security.integrity.changeName"), {
                        change: c.change,
                        what: (c.what ?? []).join(", "),
                      })}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          ) : (
            <EmptyState
              icon={ShieldCheck}
              title={intl.formatMessage(m("security.integrity.clean"))}
            />
          )}
        </div>
      )}
    </>
  );
}

export function SecurityOverview() {
  return (
    <SecurityScreen>
      <Overview />
    </SecurityScreen>
  );
}

export function SecurityFindings() {
  return (
    <SecurityScreen>
      <Findings />
    </SecurityScreen>
  );
}

export function SecurityQuarantine() {
  return (
    <SecurityScreen>
      <Quarantine />
    </SecurityScreen>
  );
}

export function SecurityIntegrity() {
  return (
    <SecurityScreen>
      <Integrity />
    </SecurityScreen>
  );
}
