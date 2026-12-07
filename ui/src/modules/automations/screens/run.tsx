import { Link, useParams } from "@tanstack/react-router";
import { Check, CircleStop, X } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { useShowOnScreen } from "@/app/contributions";
import { usePermission } from "@/app/modules";
import { runAction } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import { Alert, Badge } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Input } from "@/design/components/ui/input";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import { kindNames, paths, type Run, type StepRecord, useRun, useWorkflow } from "../api";
import {
  BackLink,
  Fact,
  Gate,
  m,
  RunStateBadge,
  Section,
  StepStateBadge,
  useChange,
  withScreenMessages,
} from "../parts";

const ended = (state: string) =>
  ["succeeded", "failed", "canceled", "rejected", "skipped"].includes(state);

/** A value as indented JSON, for results, inputs and variables. */
function JsonBlock({ value }: { value: unknown }) {
  return (
    <pre
      className="max-h-80 overflow-auto rounded-md bg-muted p-3 font-mono text-xs"
      translate="no"
    >
      {JSON.stringify(value, null, 2)}
    </pre>
  );
}

/** One step of a run: where it got, what it changed and what it logged. */
function StepItem({ record, run }: { record: StepRecord; run: Run }) {
  const intl = useIntl();
  const format = useFormat();
  const current = run.steps?.[run.step]?.id === record.id && !ended(run.state);
  return (
    <li
      className={`flex flex-col gap-2 rounded-lg border bg-card p-4 ${current ? "border-primary" : "border-border"}`}
      aria-current={current ? "step" : undefined}
    >
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="flex flex-wrap items-center gap-2">
          <span className="font-medium">{record.name || record.id}</span>
          <Badge variant="outline">
            {intl.formatMessage(m("automations.step.type"), { type: record.type })}
          </Badge>
          {record.attempts && record.attempts > 1 ? (
            <span className="text-muted-foreground text-xs">
              {intl.formatMessage(m("automations.step.attempts"), { attempts: record.attempts })}
            </span>
          ) : null}
        </span>
        <StepStateBadge state={record.state} />
      </div>
      {record.started ? (
        <p className="text-muted-foreground text-xs">
          {record.ended
            ? intl.formatMessage(m("automations.step.took"), {
                started: format.dateTime(new Date(record.started)),
                seconds: Math.max(
                  0,
                  Math.round((Date.parse(record.ended) - Date.parse(record.started)) / 1000),
                ),
              })
            : intl.formatMessage(m("automations.step.since"), {
                started: format.dateTime(new Date(record.started)),
              })}
        </p>
      ) : null}
      {record.error ? <p className="text-danger text-sm">{record.error}</p> : null}
      {record.decision ? (
        <p className="text-sm">
          {record.decision.comment
            ? intl.formatMessage(m("automations.step.decisionComment"), {
                approved: record.decision.approved,
                by: record.decision.by,
                comment: record.decision.comment,
              })
            : intl.formatMessage(m("automations.step.decision"), {
                approved: record.decision.approved,
                by: record.decision.by,
              })}
        </p>
      ) : null}
      {record.changeSet ? (
        <Link
          to={`/changes/${encodeURIComponent(record.changeSet)}`}
          className="w-fit text-primary text-sm underline-offset-4 hover:underline"
        >
          {intl.formatMessage(m("automations.step.changeSet"))}
        </Link>
      ) : null}
      {(record.logs ?? []).length > 0 ? (
        <ol className="flex flex-col gap-0.5 rounded-md bg-muted p-3 font-mono text-xs">
          {(record.logs ?? []).map((line, i) => (
            <li
              // Lines are only ever added, so their place identifies them.
              // biome-ignore lint/suspicious/noArrayIndexKey: log lines have no ID of their own
              key={i}
              className={
                line.level === "error"
                  ? "text-danger"
                  : line.level === "warning"
                    ? "text-warning"
                    : ""
              }
            >
              <time className="text-muted-foreground">{format.time(new Date(line.at))}</time>{" "}
              {line.message}
              {line.detail ? (
                <span className="block whitespace-pre-wrap ps-4 text-muted-foreground">
                  {line.detail}
                </span>
              ) : null}
            </li>
          ))}
        </ol>
      ) : null}
      {record.result !== undefined && record.result !== null ? (
        <details>
          <summary className="cursor-pointer text-muted-foreground text-sm">
            {intl.formatMessage(m("automations.step.result"))}
          </summary>
          <JsonBlock value={record.result} />
        </details>
      ) : null}
    </li>
  );
}

/** A run: what started it, each step's state and logs, and the decisions it waits for. */
function RunScreen() {
  const intl = useIntl();
  const api = useApi();
  const format = useFormat();
  const allowed = usePermission();
  const { workflowId, runId } = useParams({ strict: false }) as {
    workflowId: string;
    runId: string;
  };
  // The run belongs to its workflow, which the command bar and the
  // assistant offer what they have for.
  const { kind, data: workflowView } = useWorkflow(workflowId);
  useShowOnScreen(kind && workflowView ? { kind: kind.name, resource: workflowView } : null);
  const query = useRun(runId);
  const [comment, setComment] = useState("");
  const change = useChange({ onApplied: () => setComment("") });
  const run = query.data;
  const body = (() => {
    if (!run) {
      return null;
    }
    const decide = (action: "approve" | "reject") =>
      kind &&
      change.start(
        intl.formatMessage(
          m(action === "approve" ? "automations.run.approveTitle" : "automations.run.rejectTitle"),
          { name: run.workflowName },
        ),
        undefined,
        {
          send: (options) =>
            runAction(
              api,
              kind,
              run.workflow,
              action,
              { run: run.id, ...(comment.trim() ? { comment: comment.trim() } : {}) },
              options,
            ),
        },
      );
    const cancel = () =>
      kind &&
      change.start(
        intl.formatMessage(m("automations.run.cancelTitle"), { name: run.workflowName }),
        intl.formatMessage(m("automations.run.cancelDescription")),
        {
          send: (options) => runAction(api, kind, run.workflow, "cancel", { run: run.id }, options),
        },
      );
    const approval = run.state === "waiting" && run.waiting?.reason === "approval";
    return (
      <div className="mx-auto flex max-w-4xl flex-col gap-8">
        <header className="flex flex-col gap-3">
          <BackLink to={paths.workflow(workflowId)}>
            {intl.formatMessage(m("automations.run.back"), { name: run.workflowName })}
          </BackLink>
          <div className="flex flex-wrap items-start justify-between gap-4">
            <div className="flex min-w-0 flex-col gap-1">
              <h1 className="flex flex-wrap items-center gap-2 font-semibold text-2xl">
                {intl.formatMessage(m("automations.run.title"), { name: run.workflowName })}
                <RunStateBadge state={run.state} dryRun={run.dryRun ?? false} />
              </h1>
              <p className="font-mono text-muted-foreground text-xs">{run.id}</p>
            </div>
            {!ended(run.state) && allowed(`${kindNames.workflow}.cancel`) ? (
              <Button variant="outline" onClick={cancel}>
                <CircleStop aria-hidden="true" />
                {intl.formatMessage(m("automations.run.cancel"))}
              </Button>
            ) : null}
          </div>
        </header>

        {run.error ? (
          <Alert tone="danger" title={intl.formatMessage(m("automations.run.error"))}>
            {run.error}
          </Alert>
        ) : null}

        {approval ? (
          <Alert
            tone="warning"
            title={intl.formatMessage(m("automations.run.waitingApproval"))}
            actions={
              <div className="flex flex-wrap gap-2">
                {allowed(`${kindNames.workflow}.reject`) ? (
                  <Button variant="outline" onClick={() => decide("reject")}>
                    <X aria-hidden="true" />
                    {intl.formatMessage(m("automations.run.reject"))}
                  </Button>
                ) : null}
                {allowed(`${kindNames.workflow}.approve`) ? (
                  <Button onClick={() => decide("approve")}>
                    <Check aria-hidden="true" />
                    {intl.formatMessage(m("automations.run.approve"))}
                  </Button>
                ) : null}
              </div>
            }
          >
            <div className="flex flex-col gap-3">
              {run.waiting?.message ? <p>{run.waiting.message}</p> : null}
              {run.waiting?.until ? (
                <p className="text-sm">
                  {intl.formatMessage(m("automations.run.decideBy"), {
                    when: format.dateTime(new Date(run.waiting.until)),
                  })}
                </p>
              ) : null}
              <Field label={intl.formatMessage(m("automations.run.comment"))}>
                <Input value={comment} onChange={(e) => setComment(e.target.value)} />
              </Field>
            </div>
          </Alert>
        ) : (run.state === "waiting" || run.state === "queued") && run.waiting ? (
          <Alert
            tone="info"
            title={intl.formatMessage(m("automations.run.waiting"), { reason: run.waiting.reason })}
          >
            {run.waiting.until
              ? intl.formatMessage(m("automations.run.until"), {
                  when: format.dateTime(new Date(run.waiting.until)),
                })
              : null}
          </Alert>
        ) : null}

        <dl className="grid gap-4 rounded-lg border border-border bg-card p-4 sm:grid-cols-3">
          <Fact label={intl.formatMessage(m("automations.runs.trigger"))}>
            {intl.formatMessage(m("automations.run.triggerText"), {
              type: run.trigger.type,
              by: run.trigger.by ?? "",
              event: run.trigger.eventType ?? "",
            })}
          </Fact>
          <Fact label={intl.formatMessage(m("automations.runs.started"))}>
            <time dateTime={run.started ?? run.queued}>
              {format.dateTime(new Date(run.started ?? run.queued))}
            </time>
          </Fact>
          <Fact label={intl.formatMessage(m("automations.run.ended"))}>
            {run.ended ? (
              <time dateTime={run.ended}>{format.dateTime(new Date(run.ended))}</time>
            ) : (
              intl.formatMessage(m("automations.run.notEnded"))
            )}
          </Fact>
        </dl>

        {run.redacted ? (
          <Alert tone="info" title={intl.formatMessage(m("automations.run.redactedTitle"))}>
            {intl.formatMessage(m("automations.run.redacted"))}
          </Alert>
        ) : null}

        <Section title={intl.formatMessage(m("automations.run.steps"))}>
          <ol className="flex flex-col gap-2">
            {(run.steps ?? []).map((s) => (
              <StepItem key={s.id} record={s} run={run} />
            ))}
          </ol>
        </Section>

        {run.inputs && Object.keys(run.inputs).length > 0 ? (
          <Section title={intl.formatMessage(m("automations.run.inputs"))}>
            <JsonBlock value={run.inputs} />
          </Section>
        ) : null}
        {run.vars && Object.keys(run.vars).length > 0 ? (
          <Section title={intl.formatMessage(m("automations.run.vars"))}>
            <JsonBlock value={run.vars} />
          </Section>
        ) : null}
        {run.trigger.data !== undefined && run.trigger.data !== null ? (
          <Section title={intl.formatMessage(m("automations.run.triggerData"))}>
            <JsonBlock value={run.trigger.data} />
          </Section>
        ) : null}
      </div>
    );
  })();
  return (
    <Gate
      pending={query.isPending}
      error={query.error}
      failed={intl.formatMessage(m("automations.run.failed"))}
      onRetry={() => void query.refetch()}
    >
      {body}
      {change.dialog}
    </Gate>
  );
}

export default withScreenMessages(RunScreen);
