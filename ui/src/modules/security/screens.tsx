import { Link } from "@tanstack/react-router";
import { FileCheck, ShieldAlert, ShieldCheck } from "lucide-react";
import { type ReactNode, useId, useRef, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { newIdempotencyKey } from "@/app/screens/changes/api";
import { runAction } from "@/app/screens/resources/api";
import { useKinds } from "@/app/screens/resources/kinds";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { ConfirmDialog } from "@/design/components/ui/confirm-dialog";
import { Alert, Badge } from "@/design/components/ui/display";
import { Input } from "@/design/components/ui/input";
import { EmptyState, ErrorState, StatTile } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/design/components/ui/tabs";
import { toast } from "@/design/components/ui/toaster";
import { errorMessage } from "@/lib/errors";
import { useFormat } from "@/lib/format";
import {
  base,
  type Finding,
  purgeQuarantined,
  type QuarantinedFile,
  quarantineFinding,
  restoreQuarantined,
  type SettableState,
  setFindingState,
  updateSignatures,
  useEngines,
  useFindings,
  useIntegrityReport,
  useQuarantine,
  useRuns,
  useSecurityActions,
  useSecuritySummary,
} from "./api";
import { useSecurityChange } from "./change";
import { m } from "./ids";
import { Header, Loading, SecurityScreen } from "./parts";

const severityVariant = { critical: "danger", high: "warning", medium: "info" } as const;

function SeverityBadge({ severity }: { severity: Finding["severity"] }) {
  const intl = useIntl();
  return (
    <Badge variant={severityVariant[severity]}>
      {intl.formatMessage(m("security.severity"), { severity })}
    </Badge>
  );
}

/** What a preview found, as the dialog shows it. */
type PreviewState =
  | { step: "loading" }
  // What the action would do, in its own words.
  | { step: "ready"; detail: ReactNode }
  | { step: "failed"; message: string };

/** How long typing in a dialog's field waits before previewing again. */
const previewDelay = 400;

/**
 * An action that asks first: opening it previews the change with a dry
 * run, which changes nothing, and confirming sends it with the key made
 * for that preview, so a retry is answered as the first try was. Nothing
 * is sent without a preview that worked: when it didn't, the dialog's
 * button previews again. A field, such as where a file goes, previews
 * again as it is edited, with a new key, since it is another request.
 */
function PreviewedAction({
  trigger,
  title,
  description,
  confirmLabel,
  destructive = false,
  field,
  preview,
  run,
  done,
}: {
  trigger: ReactNode;
  title: string;
  description: string;
  confirmLabel: string;
  destructive?: boolean;
  field?: { label: string; initial: string };
  /** Runs the dry run with the field's value and says what the change would do. */
  preview: (value: string) => Promise<ReactNode>;
  run: (key: string, value: string) => Promise<unknown>;
  done: string;
}) {
  const intl = useIntl();
  const fieldId = useId();
  const [key, setKey] = useState("");
  const [value, setValue] = useState(field?.initial ?? "");
  const [state, setState] = useState<PreviewState>({ step: "loading" });
  const [busy, setBusy] = useState(false);
  // Each preview's turn; one that answers after a later one started, or
  // after the dialog closed, is dropped.
  const turn = useRef(0);
  const timer = useRef<ReturnType<typeof setTimeout> | undefined>(undefined);
  const start = (input: string) => {
    const at = ++turn.current;
    setKey(newIdempotencyKey());
    setState({ step: "loading" });
    preview(input).then(
      (detail) => at === turn.current && setState({ step: "ready", detail }),
      (e) => at === turn.current && setState({ step: "failed", message: errorMessage(intl, e) }),
    );
  };
  const onOpenChange = (open: boolean) => {
    clearTimeout(timer.current);
    turn.current++;
    if (open) {
      const input = field?.initial ?? "";
      setValue(input);
      start(input);
    }
  };
  const onEdit = (input: string) => {
    setValue(input);
    turn.current++;
    setState({ step: "loading" });
    clearTimeout(timer.current);
    timer.current = setTimeout(() => start(input), previewDelay);
  };
  const failed = state.step === "failed";
  return (
    <ConfirmDialog
      trigger={trigger}
      onOpenChange={onOpenChange}
      title={title}
      description={description}
      confirmLabel={failed ? intl.formatMessage(m("security.preview.again")) : confirmLabel}
      destructive={destructive}
      busy={busy || state.step === "loading"}
      onConfirm={async () => {
        if (state.step !== "ready") {
          // Rejecting keeps the dialog open, now previewing again.
          start(value);
          throw new Error("previewing again");
        }
        setBusy(true);
        try {
          await run(key, value);
          toast.success(done);
        } catch (e) {
          // The dialog stays open, saying what went wrong.
          toast.error(errorMessage(intl, e));
          throw e;
        } finally {
          setBusy(false);
        }
      }}
    >
      {field ? (
        <div className="flex flex-col gap-1.5">
          <label htmlFor={fieldId} className="font-medium text-sm">
            {field.label}
          </label>
          <Input
            id={fieldId}
            className="font-mono"
            value={value}
            onChange={(e) => onEdit(e.target.value)}
            autoComplete="off"
            spellCheck={false}
          />
        </div>
      ) : null}
      <div
        className={
          destructive
            ? "rounded-md border border-critical-border px-3 py-2 text-sm"
            : "rounded-md border border-border px-3 py-2 text-sm"
        }
        aria-live="polite"
      >
        {state.step === "loading"
          ? intl.formatMessage(m("security.preview.loading"))
          : state.step === "failed"
            ? intl.formatMessage(m("security.preview.failed"), { reason: state.message })
            : state.detail}
      </div>
    </ConfirmDialog>
  );
}

/** Where a finding's file is: its path, or the file inside an upload. */
function FindingFile({ finding }: { finding: Finding }) {
  const intl = useIntl();
  if (!finding.entry) {
    return <>{finding.path}</>;
  }
  return (
    <>
      {intl.formatMessage(m("security.findings.inArchive"), {
        entry: finding.entry,
        archive: finding.path,
      })}
    </>
  );
}

/** A button that loads the next page of a list. */
function MorePages({
  next,
  loading,
  onMore,
}: {
  next: boolean;
  loading: boolean;
  onMore: () => void;
}) {
  const intl = useIntl();
  if (!next) {
    return null;
  }
  return (
    <div>
      <Button variant="outline" busy={loading} onClick={onMore}>
        {intl.formatMessage(m("security.more"))}
      </Button>
    </div>
  );
}

function Overview() {
  const intl = useIntl();
  const f = useFormat();
  const can = usePermission();
  const summary = useSecuritySummary();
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
          value={summary.data ? String(summary.data.open) : f.none}
          icon={ShieldAlert}
        />
        <StatTile
          label={intl.formatMessage(m("security.overview.quarantined"))}
          value={
            summary.data?.quarantined === undefined ? f.none : String(summary.data.quarantined)
          }
          icon={ShieldCheck}
        />
        <StatTile
          label={intl.formatMessage(m("security.overview.integrity"))}
          value={integrity.data?.baseline ? String(differs) : f.none}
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
                    updated: clam.updated ? f.dateTime(new Date(clam.updated)) : f.none,
                  })}
                </span>
                {can("security.signatures.update") ? (
                  <PreviewedAction
                    trigger={
                      <Button variant="outline" size="sm">
                        {intl.formatMessage(m("security.engines.update"))}
                      </Button>
                    }
                    title={intl.formatMessage(m("security.engines.updateTitle"))}
                    description={intl.formatMessage(m("security.engines.updateDescription"))}
                    confirmLabel={intl.formatMessage(m("security.engines.update"))}
                    preview={() =>
                      updateSignatures(actions.api, { dryRun: true }).then(() =>
                        intl.formatMessage(m("security.preview.signatures")),
                      )
                    }
                    run={(key) => actions.signatures.mutateAsync({ key })}
                    done={intl.formatMessage(m("security.engines.updating"))}
                  />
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

/** What someone who manages findings may do with one, each previewed first. */
function FindingActions({
  finding: x,
  actions,
}: {
  finding: Finding;
  actions: ReturnType<typeof useSecurityActions>;
}) {
  const intl = useIntl();
  const f = useFormat();
  const file = x.entry || x.path;
  const stateName = (state: Finding["state"]) =>
    intl.formatMessage(m("security.findings.stateName"), { state });
  const mark = (
    state: SettableState,
    label: string,
    variant: "outline" | "ghost",
    title: string,
    description: string,
    done: string,
  ) => (
    <PreviewedAction
      trigger={
        <Button size="sm" variant={variant}>
          {label}
        </Button>
      }
      title={title}
      description={description}
      confirmLabel={label}
      preview={() =>
        setFindingState(actions.api, x.id, state, { dryRun: true }).then((after) =>
          intl.formatMessage(m("security.preview.state"), {
            file,
            from: stateName(x.state),
            to: stateName(after.state),
          }),
        )
      }
      run={(key) => actions.setState.mutateAsync({ id: x.id, state, key })}
      done={done}
    />
  );
  if (x.state === "ignored" || x.state === "resolved") {
    return mark(
      "open",
      intl.formatMessage(m("security.findings.reopen")),
      "ghost",
      intl.formatMessage(m("security.findings.reopenTitle"), { file }),
      intl.formatMessage(m("security.findings.reopenDescription")),
      intl.formatMessage(m("security.findings.reopened")),
    );
  }
  if (x.state !== "open") {
    return null;
  }
  return (
    <>
      {x.entry ? null : (
        <PreviewedAction
          trigger={
            <Button size="sm" variant="outline">
              {intl.formatMessage(m("security.findings.quarantine"))}
            </Button>
          }
          title={intl.formatMessage(m("security.findings.quarantineTitle"), { file })}
          description={intl.formatMessage(m("security.findings.quarantineDescription"))}
          confirmLabel={intl.formatMessage(m("security.findings.quarantine"))}
          preview={() =>
            quarantineFinding(actions.api, x.id, { dryRun: true }).then((q) =>
              intl.formatMessage(m("security.preview.quarantine"), {
                file: q.path,
                size: f.bytes(q.size),
                expires: f.date(new Date(q.expires)),
              }),
            )
          }
          run={(key) => actions.quarantine.mutateAsync({ id: x.id, key })}
          done={intl.formatMessage(m("security.findings.quarantined"))}
        />
      )}
      {mark(
        "ignored",
        intl.formatMessage(m("security.findings.ignore")),
        "outline",
        intl.formatMessage(m("security.findings.ignoreTitle"), { file }),
        intl.formatMessage(m("security.findings.ignoreDescription")),
        intl.formatMessage(m("security.findings.ignored")),
      )}
      {mark(
        "resolved",
        intl.formatMessage(m("security.findings.resolve")),
        "ghost",
        intl.formatMessage(m("security.findings.resolveTitle"), { file }),
        intl.formatMessage(m("security.findings.resolveDescription")),
        intl.formatMessage(m("security.findings.resolved")),
      )}
    </>
  );
}

/** The findings' tabs: one per state, open first, and all of them. */
const findingTabs = ["open", "quarantined", "ignored", "resolved", "all"] as const;

/** The findings in one state, or in all, a page at a time. */
function FindingsTable({ state }: { state?: Finding["state"] }) {
  const intl = useIntl();
  const f = useFormat();
  const can = usePermission();
  const findings = useFindings(state);
  const actions = useSecurityActions();
  const manage = can("security.finding.manage");
  const items = findings.data?.pages.flatMap((p) => p.items ?? []) ?? [];
  if (findings.isPending) {
    return <Loading />;
  }
  if (findings.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("security.loadFailed"))}
        error={errorMessage(intl, findings.error)}
        onRetry={() => findings.refetch()}
      />
    );
  }
  if (items.length === 0) {
    return (
      <EmptyState
        icon={ShieldCheck}
        title={intl.formatMessage(m("security.findings.empty"), { state: state ?? "all" })}
      />
    );
  }
  return (
    <div className="flex flex-col gap-4">
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>{intl.formatMessage(m("security.findings.file"))}</TableHead>
            <TableHead>{intl.formatMessage(m("security.findings.what"))}</TableHead>
            <TableHead>{intl.formatMessage(m("security.findings.seen"))}</TableHead>
            <TableHead>{intl.formatMessage(m("security.findings.state"))}</TableHead>
            {manage ? (
              <TableHead className="sr-only">{intl.formatMessage(m("security.actions"))}</TableHead>
            ) : null}
          </TableRow>
        </TableHeader>
        <TableBody>
          {items.map((x) => (
            <TableRow key={x.id}>
              <TableCell className="max-w-80 break-all font-mono text-xs">
                <FindingFile finding={x} />
              </TableCell>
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
                    <FindingActions finding={x} actions={actions} />
                  </div>
                </TableCell>
              ) : null}
            </TableRow>
          ))}
        </TableBody>
      </Table>
      <MorePages
        next={findings.hasNextPage}
        loading={findings.isFetchingNextPage}
        onMore={() => void findings.fetchNextPage()}
      />
    </div>
  );
}

function Findings() {
  const intl = useIntl();
  return (
    <>
      <Header
        title={intl.formatMessage(m("security.section.findings"))}
        description={intl.formatMessage(m("security.findings.description"))}
      />
      <Tabs defaultValue="open" className="flex flex-col">
        <TabsList aria-label={intl.formatMessage(m("security.findings.tabs"))}>
          {findingTabs.map((tab) => (
            <TabsTrigger key={tab} value={tab}>
              {intl.formatMessage(m("security.findings.tab"), { state: tab })}
            </TabsTrigger>
          ))}
        </TabsList>
        {findingTabs.map((tab) => (
          <TabsContent key={tab} value={tab}>
            <FindingsTable state={tab === "all" ? undefined : tab} />
          </TabsContent>
        ))}
      </Tabs>
    </>
  );
}

/** What someone who manages the quarantine may do with a file, previewed first. */
function QuarantineActions({
  file: q,
  actions,
}: {
  file: QuarantinedFile;
  actions: ReturnType<typeof useSecurityActions>;
}) {
  const intl = useIntl();
  const f = useFormat();
  return (
    <>
      <PreviewedAction
        trigger={
          <Button size="sm" variant="outline">
            {intl.formatMessage(m("security.quarantine.restore"))}
          </Button>
        }
        title={intl.formatMessage(m("security.quarantine.restoreTitle"), { path: q.path })}
        description={intl.formatMessage(m("security.quarantine.restoreDescription"))}
        confirmLabel={intl.formatMessage(m("security.quarantine.restore"))}
        field={{ label: intl.formatMessage(m("security.quarantine.restorePath")), initial: q.path }}
        preview={(dest) =>
          restoreQuarantined(actions.api, q.id, dest.trim() || q.path, { dryRun: true }).then(() =>
            intl.formatMessage(m("security.preview.restore"), { file: dest.trim() || q.path }),
          )
        }
        run={(key, dest) =>
          actions.restore.mutateAsync({ id: q.id, path: dest.trim() || q.path, key })
        }
        done={intl.formatMessage(m("security.quarantine.restored"))}
      />
      <PreviewedAction
        trigger={
          <Button size="sm" variant="destructive">
            {intl.formatMessage(m("security.quarantine.delete"))}
          </Button>
        }
        destructive
        title={intl.formatMessage(m("security.quarantine.deleteTitle"), { path: q.path })}
        description={intl.formatMessage(m("security.quarantine.deleteDescription"))}
        confirmLabel={intl.formatMessage(m("security.quarantine.delete"))}
        preview={() =>
          purgeQuarantined(actions.api, q.id, { dryRun: true }).then((gone) =>
            intl.formatMessage(m("security.preview.delete"), {
              file: gone.path,
              size: f.bytes(gone.size),
              at: f.dateTime(new Date(gone.at)),
            }),
          )
        }
        run={(key) => actions.purge.mutateAsync({ id: q.id, key })}
        done={intl.formatMessage(m("security.quarantine.deleted"))}
      />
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
  const items = files.data?.pages.flatMap((p) => p.items ?? []) ?? [];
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
      ) : items.length === 0 ? (
        <EmptyState icon={ShieldCheck} title={intl.formatMessage(m("security.quarantine.empty"))} />
      ) : (
        <div className="flex flex-col gap-4">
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
              {items.map((q) => (
                <TableRow key={q.id}>
                  <TableCell className="max-w-80 break-all font-mono text-xs">{q.path}</TableCell>
                  <TableCell>{q.reason}</TableCell>
                  <TableCell className="tabular-nums">{f.bytes(q.size)}</TableCell>
                  <TableCell>{f.date(new Date(q.expires))}</TableCell>
                  {manage ? (
                    <TableCell>
                      <div className="flex flex-wrap justify-end gap-2">
                        <QuarantineActions file={q} actions={actions} />
                      </div>
                    </TableCell>
                  ) : null}
                </TableRow>
              ))}
            </TableBody>
          </Table>
          <MorePages
            next={files.hasNextPage}
            loading={files.isFetchingNextPage}
            onMore={() => void files.fetchNextPage()}
          />
        </div>
      )}
    </>
  );
}

/** Checking the watched files now and accepting what changed, each previewed first. */
function IntegrityActions({ id, differs }: { id: string; differs: boolean }) {
  const intl = useIntl();
  const api = useSecurityActions().api;
  const can = usePermission();
  const kind = useKinds().data?.find((k) => k.name === "security.integrity");
  const change = useSecurityChange();
  if (!kind) {
    return null;
  }
  const act = (action: "check" | "accept", title: string, description: string) =>
    change.start(title, description, {
      send: (options) =>
        runAction(api, kind, id, action, action === "accept" ? {} : undefined, options),
    });
  return (
    <>
      {can("security.integrity.check") ? (
        <Button
          variant={differs ? "outline" : "default"}
          onClick={() =>
            act(
              "check",
              intl.formatMessage(m("security.integrity.checkTitle")),
              intl.formatMessage(m("security.integrity.checkDescription")),
            )
          }
        >
          {intl.formatMessage(m("security.integrity.check"))}
        </Button>
      ) : null}
      {differs && can("security.integrity.accept") ? (
        <Button
          onClick={() =>
            act(
              "accept",
              intl.formatMessage(m("security.integrity.acceptTitle")),
              intl.formatMessage(m("security.integrity.acceptDescription")),
            )
          }
        >
          {intl.formatMessage(m("security.integrity.accept"))}
        </Button>
      ) : null}
      {change.dialog}
    </>
  );
}

function Integrity() {
  const intl = useIntl();
  const f = useFormat();
  const can = usePermission();
  const report = useIntegrityReport(true);
  const check = report.data?.check;
  const pending = check && !check.accepted;
  const differs = Boolean(
    pending && (check.rekeyed || check.changed + check.added + check.removed > 0),
  );
  const id = report.data?.integrity;
  return (
    <>
      <Header
        title={intl.formatMessage(m("security.section.integrity"))}
        description={intl.formatMessage(m("security.integrity.description"))}
        actions={
          <>
            {id && report.data?.baseline ? <IntegrityActions id={id} differs={differs} /> : null}
            {can("security.integrity.update") ? (
              <Button asChild variant="ghost">
                <Link to={`${base}/integrity`}>
                  <FileCheck aria-hidden="true" />
                  {intl.formatMessage(m("security.integrity.settings"))}
                </Link>
              </Button>
            ) : null}
          </>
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
          {report.data.failed ? (
            <Alert tone="danger" title={intl.formatMessage(m("security.integrity.failed"))}>
              {report.data.failed}
            </Alert>
          ) : null}
          {pending && check.rekeyed ? (
            <Alert tone="warning" title={intl.formatMessage(m("security.integrity.rekeyed"))}>
              {intl.formatMessage(m("security.integrity.rekeyedHelp"))}
            </Alert>
          ) : null}
          {check && (check.changes ?? []).length > 0 ? (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>{intl.formatMessage(m("security.findings.file"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("security.integrity.change"))}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {(check.changes ?? []).map((c) => (
                  <TableRow key={c.path}>
                    <TableCell className="break-all font-mono text-xs">{c.path}</TableCell>
                    <TableCell>
                      {intl.formatMessage(m("security.integrity.changeName"), {
                        change: c.change,
                        what: intl.formatList(
                          (c.what ?? []).map((w) =>
                            intl.formatMessage(m("security.integrity.what"), { what: w }),
                          ),
                        ),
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
