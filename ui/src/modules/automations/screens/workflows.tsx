import { Link } from "@tanstack/react-router";
import { ChevronRight, FileUp, History, Plus, Search, Sparkles, Workflow } from "lucide-react";
import { useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { isOn, useModuleStates, usePermission } from "@/app/modules";
import { useShell } from "@/app/shell-state";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Alert, Badge } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Input, Textarea } from "@/design/components/ui/input";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { useFormat } from "@/lib/format";
import {
  kindNames,
  paths,
  type RunSummary,
  templatePath,
  useLatestRuns,
  useOverview,
  useTemplates,
  useWorkflows,
  type Workflow as WorkflowResource,
} from "../api";
import {
  Gate,
  m,
  RunStateBadge,
  Section,
  triggerText,
  WorkflowStateBadge,
  withScreenMessages,
} from "../parts";

/**
 * A workflow at a glance: what starts it, when it runs next and how its
 * last run went, or that it hasn't run, once that is known.
 */
function WorkflowRow({
  workflow,
  last,
  neverRan,
}: {
  workflow: WorkflowResource;
  last?: RunSummary;
  neverRan: boolean;
}) {
  const intl = useIntl();
  const format = useFormat();
  const next = workflow.status?.next?.[0];
  return (
    <li>
      <Link
        to={paths.workflow(workflow.id)}
        className="flex items-center gap-4 rounded-lg border border-border bg-card p-4 hover:bg-accent focus-visible:focus-ring"
      >
        <span className="flex min-w-0 flex-1 flex-col gap-1">
          <span className="flex flex-wrap items-center gap-2">
            <span className="truncate font-medium">{workflow.spec.name}</span>
            <WorkflowStateBadge workflow={workflow} />
          </span>
          <span className="truncate text-muted-foreground text-sm">
            {workflow.spec.description ||
              intl.formatMessage(m("automations.list.steps"), {
                steps: workflow.spec.steps?.length ?? 0,
              })}
          </span>
          <span className="flex flex-wrap gap-1">
            {(workflow.spec.triggers ?? []).map((t) => (
              <Badge key={t.id} variant="outline">
                {triggerText(intl, t)}
              </Badge>
            ))}
          </span>
        </span>
        <span className="hidden w-52 flex-col items-end gap-1 text-end sm:flex">
          {last ? <RunStateBadge state={last.state} dryRun={last.dryRun ?? false} /> : null}
          {last || neverRan ? (
            <span className="text-muted-foreground text-xs">
              {last
                ? intl.formatMessage(m("automations.list.lastRun"), {
                    when: format.relative(new Date(last.queued)),
                  })
                : intl.formatMessage(m("automations.list.neverRan"))}
            </span>
          ) : null}
          {next && !workflow.spec.disabled ? (
            <span className="text-muted-foreground text-xs">
              {intl.formatMessage(m("automations.list.nextRun"), {
                when: format.dateTime(new Date(next.at)),
              })}
            </span>
          ) : null}
        </span>
        <ChevronRight
          className="size-4 shrink-0 text-muted-foreground rtl:rotate-180"
          aria-hidden="true"
        />
      </Link>
    </li>
  );
}

/**
 * Asks the assistant to draft a workflow from plain words, as an
 * automations job, which the assistant's routing may give a model of its
 * own; it previews the workflow as a dry run and saves it only once the
 * person agrees.
 */
function Describe() {
  const intl = useIntl();
  const { assistant, ask } = useShell();
  const [text, setText] = useState("");
  if (!assistant) {
    return null;
  }
  const send = () => {
    if (text.trim() === "") {
      return;
    }
    ask(
      intl.formatMessage(m("automations.describe.prompt"), { text: text.trim() }),
      undefined,
      "automations",
    );
    setText("");
  };
  return (
    <Card>
      <CardHeader>
        <CardTitle className="flex items-center gap-2">
          <Sparkles className="size-4" aria-hidden="true" />
          {intl.formatMessage(m("automations.describe.title"))}
        </CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        <Field
          label={intl.formatMessage(m("automations.describe.label"))}
          description={intl.formatMessage(m("automations.describe.help"))}
        >
          <Textarea
            value={text}
            rows={3}
            placeholder={intl.formatMessage(m("automations.describe.placeholder"))}
            onChange={(e) => setText(e.target.value)}
          />
        </Field>
        <div>
          <Button variant="outline" onClick={send} disabled={text.trim() === ""}>
            <Sparkles aria-hidden="true" />
            {intl.formatMessage(m("automations.describe.send"))}
          </Button>
        </div>
      </CardContent>
    </Card>
  );
}

/** Templates from the catalogs, which the marketplace installs as workflows. */
function Templates() {
  const intl = useIntl();
  const states = useModuleStates();
  const offered = isOn(states, "marketplace");
  const templates = useTemplates(offered);
  if (!offered || !templates.data || templates.data.length === 0) {
    return null;
  }
  return (
    <Section
      title={intl.formatMessage(m("automations.templates.title"))}
      description={intl.formatMessage(m("automations.templates.description"))}
    >
      <ul className="grid gap-2 sm:grid-cols-2">
        {templates.data.map((item) => (
          <li key={`${item.catalog}/${item.id}`}>
            <Link
              to={templatePath(item)}
              className="flex h-full flex-col gap-1 rounded-lg border border-border bg-card p-4 hover:bg-accent focus-visible:focus-ring"
            >
              <span className="flex flex-wrap items-center gap-2">
                <span className="font-medium">{item.name}</span>
                {item.official ? (
                  <Badge variant="info">
                    {intl.formatMessage(m("automations.templates.official"))}
                  </Badge>
                ) : null}
              </span>
              <span className="text-muted-foreground text-sm">{item.summary}</span>
            </Link>
          </li>
        ))}
      </ul>
    </Section>
  );
}

/** Every workflow the person can see, with the one thing most people come for: making one. */
function Workflows() {
  const intl = useIntl();
  const allowed = usePermission();
  const { workflows, isPending, error, refetch } = useWorkflows();
  const latest = useLatestRuns();
  const [query, setQuery] = useState("");
  const overview = useOverview();
  const approvals = overview.data?.waiting ?? [];
  const waiting = overview.data?.approvals ?? 0;
  const shown = useMemo(() => {
    const q = query.trim().toLowerCase();
    return q
      ? workflows.filter(
          (w) =>
            w.spec.name.toLowerCase().includes(q) ||
            (w.spec.description ?? "").toLowerCase().includes(q),
        )
      : workflows;
  }, [workflows, query]);
  const canCreate = allowed(`${kindNames.workflow}.create`);
  const add = canCreate ? (
    <Button asChild>
      <Link to={paths.newWorkflow}>
        <Plus aria-hidden="true" />
        {intl.formatMessage(m("automations.list.add"))}
      </Link>
    </Button>
  ) : null;
  return (
    <Gate pending={false} error={null} failed={intl.formatMessage(m("automations.list.failed"))}>
      <div className="mx-auto flex max-w-4xl flex-col gap-6">
        <header className="flex flex-wrap items-end justify-between gap-4">
          <div className="flex flex-col gap-1">
            <h1 className="font-semibold text-2xl">
              {intl.formatMessage(m("automations.list.title"))}
            </h1>
            <p className="text-muted-foreground">
              {intl.formatMessage(m("automations.list.description"))}
            </p>
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <Button asChild variant="outline">
              <Link to={paths.runs}>
                <History aria-hidden="true" />
                {intl.formatMessage(m("automations.list.runs"))}
              </Link>
            </Button>
            {canCreate ? (
              <Button asChild variant="outline">
                <Link to={paths.importWorkflow}>
                  <FileUp aria-hidden="true" />
                  {intl.formatMessage(m("automations.list.import"))}
                </Link>
              </Button>
            ) : null}
            {workflows.length > 0 ? add : null}
          </div>
        </header>
        {waiting > 0 ? (
          <Alert
            tone="warning"
            title={intl.formatMessage(m("automations.list.approvals"), { count: waiting })}
          >
            <ul className="flex flex-col gap-1">
              {approvals.map((r) => (
                <li key={r.id}>
                  <Link
                    to={paths.run(r.workflow, r.id)}
                    className="text-primary underline-offset-4 hover:underline"
                  >
                    {intl.formatMessage(m("automations.list.approval"), {
                      workflow: r.workflowName,
                      step: r.step ?? "",
                    })}
                  </Link>
                </li>
              ))}
              {waiting > approvals.length ? (
                <li>
                  <Link to={paths.runs} className="text-primary underline-offset-4 hover:underline">
                    {intl.formatMessage(m("automations.list.moreApprovals"), {
                      count: waiting - approvals.length,
                    })}
                  </Link>
                </li>
              ) : null}
            </ul>
          </Alert>
        ) : null}
        {canCreate ? <Describe /> : null}
        {isPending ? (
          <div className="flex flex-col gap-2">
            <Skeleton className="h-24 w-full" />
            <Skeleton className="h-24 w-full" />
          </div>
        ) : error ? (
          <ErrorState
            title={intl.formatMessage(m("automations.list.failed"))}
            error={error}
            onRetry={() => void refetch()}
          />
        ) : workflows.length === 0 ? (
          <EmptyState
            icon={Workflow}
            title={intl.formatMessage(m("automations.list.empty"))}
            description={intl.formatMessage(m("automations.list.emptyHelp"))}
            action={add}
          />
        ) : (
          <div className="flex flex-col gap-3">
            {workflows.length > 6 ? (
              <div className="relative">
                <Search
                  className="pointer-events-none absolute start-3 top-1/2 size-4 -translate-y-1/2 text-muted-foreground"
                  aria-hidden="true"
                />
                <Input
                  className="ps-9"
                  value={query}
                  onChange={(e) => setQuery(e.target.value)}
                  placeholder={intl.formatMessage(m("automations.list.search"))}
                  aria-label={intl.formatMessage(m("automations.list.search"))}
                />
              </div>
            ) : null}
            {shown.length === 0 ? (
              <p className="text-muted-foreground text-sm">
                {intl.formatMessage(m("automations.list.noMatch"))}
              </p>
            ) : (
              <ul className="flex flex-col gap-2">
                {shown.map((w) => {
                  const last = latest.data?.runs.get(w.id);
                  return (
                    <WorkflowRow
                      key={w.id}
                      workflow={w}
                      {...(last ? { last } : {})}
                      neverRan={!last && latest.data?.complete === true}
                    />
                  );
                })}
              </ul>
            )}
          </div>
        )}
        <Templates />
      </div>
    </Gate>
  );
}

export default withScreenMessages(Workflows);
