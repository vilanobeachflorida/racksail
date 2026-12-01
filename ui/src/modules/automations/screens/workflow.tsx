import { useQuery } from "@tanstack/react-query";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { Download, KeyRound, Pause, Pencil, Play, Trash2 } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { useShowOnScreen } from "@/app/contributions";
import { useSession } from "@/app/identity/session";
import { usePermission } from "@/app/modules";
import {
  deleteResource,
  listResources,
  runAction,
  updateResource,
} from "@/app/screens/resources/api";
import { type Kind, resourceTitle, useKinds } from "@/app/screens/resources/kinds";
import { Duration, When } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/design/components/ui/dialog";
import { Alert, Badge } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Input } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { toast } from "@/design/components/ui/toaster";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import { codedText } from "@/lib/coded";
import { useFormat } from "@/lib/format";
import {
  exportWorkflow,
  kindNames,
  makeWebhookAddress,
  paths,
  startedRun,
  type Trigger,
  usePersonName,
  useRuns,
  useWorkflow,
  type Workflow,
  type WorkflowInput,
} from "../api";
import {
  BackLink,
  CopyButton,
  download,
  Fact,
  Gate,
  m,
  RunStateBadge,
  Section,
  SwitchRow,
  triggerText,
  useChange,
  WorkflowStateBadge,
  withScreenMessages,
} from "../parts";

/** A value someone typed for an input, as the run takes it. */
function inputValue(input: WorkflowInput, text: string, checked: boolean): unknown {
  switch (input.type) {
    case "boolean":
      return checked;
    case "number":
      return text.trim() === "" ? undefined : Number(text);
    default:
      return text.trim() === "" ? undefined : text.trim();
  }
}

/**
 * A choice among the resources of the kind a resource input names, those
 * the person can see where the workflow belongs, or the resource's ID as
 * text when they can't be listed. The choice settles once the list has
 * answered, so it never swaps under someone typing.
 */
function ResourceInput({
  input,
  scope,
  value,
  onChange,
}: {
  input: WorkflowInput;
  scope: Workflow["scope"];
  value: string;
  onChange: (id: string) => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const kinds = useKinds();
  const kind = kinds.data?.find((k) => k.name === input.kind);
  // An account's workflow acts in the account; others reach further.
  const within = scope?.level === "account" && scope.id ? `account:${scope.id}` : "";
  const list = useQuery({
    queryKey: ["resources", kind?.name ?? "", "automations-input", within],
    queryFn: () =>
      listResources(api, kind as Kind, { limit: 1000, ...(within ? { scope: within } : {}) }),
    enabled: kind !== undefined,
    retry: false,
  });
  if (kinds.isPending || (kind !== undefined && list.isPending)) {
    return <Skeleton className="h-9 w-full" />;
  }
  const items = (list.data?.items ?? []).filter((r) => !r.deletedAt);
  if (kind && items.length > 0) {
    return (
      <Select value={value} onValueChange={onChange}>
        <SelectTrigger>
          <SelectValue placeholder={intl.formatMessage(m("automations.runDialog.choose"))} />
        </SelectTrigger>
        <SelectContent>
          {items.map((r) => (
            <SelectItem key={r.id} value={r.id}>
              {resourceTitle(kind, r)}
            </SelectItem>
          ))}
          {value && !items.some((r) => r.id === value) ? (
            // A default the person can't see stays a choice, by its ID.
            <SelectItem value={value}>{value}</SelectItem>
          ) : null}
        </SelectContent>
      </Select>
    );
  }
  return (
    <Input
      value={value}
      className="font-mono"
      spellCheck={false}
      translate="no"
      {...(kind ? { placeholder: `${kind.prefix}_…` } : {})}
      onChange={(e) => onChange(e.target.value)}
    />
  );
}

/** Asks for the inputs a run takes and whether it's a dry run, then starts it. */
function RunDialog({
  workflow,
  open,
  onOpenChange,
  onRun,
}: {
  workflow: Workflow;
  open: boolean;
  onOpenChange: (open: boolean) => void;
  onRun: (inputs: Record<string, unknown>, dryRun: boolean) => void;
}) {
  const intl = useIntl();
  const inputs = workflow.spec.inputs ?? [];
  const [texts, setTexts] = useState<Record<string, string>>(() =>
    Object.fromEntries(
      inputs.map((i) => [
        i.name,
        i.default === undefined || i.default === null ? "" : String(i.default),
      ]),
    ),
  );
  const [checks, setChecks] = useState<Record<string, boolean>>(() =>
    Object.fromEntries(inputs.map((i) => [i.name, i.default === true])),
  );
  const [dryRun, setDryRun] = useState(false);
  const missing = inputs.filter(
    (i) => i.required && i.type !== "boolean" && (texts[i.name] ?? "").trim() === "",
  );
  const submit = () => {
    const values: Record<string, unknown> = {};
    for (const i of inputs) {
      const v = inputValue(i, texts[i.name] ?? "", checks[i.name] ?? false);
      if (v !== undefined) {
        values[i.name] = v;
      }
    }
    onRun(values, dryRun);
  };
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>
            {intl.formatMessage(m("automations.runDialog.title"), { name: workflow.spec.name })}
          </DialogTitle>
          <DialogDescription>
            {intl.formatMessage(m("automations.runDialog.description"))}
          </DialogDescription>
        </DialogHeader>
        <div className="flex flex-col gap-4">
          {inputs.map((i) =>
            i.type === "boolean" ? (
              <SwitchRow
                key={i.name}
                checked={checks[i.name] ?? false}
                onCheckedChange={(v) => setChecks((c) => ({ ...c, [i.name]: v }))}
                label={i.title || i.name}
                {...(i.description ? { description: i.description } : {})}
              />
            ) : (
              <Field
                key={i.name}
                label={i.title || i.name}
                {...(i.description ? { description: i.description } : {})}
                {...(i.required
                  ? {
                      required: true,
                      requiredLabel: intl.formatMessage(m("automations.required")),
                    }
                  : {})}
              >
                {i.type === "resource" ? (
                  <ResourceInput
                    input={i}
                    scope={workflow.scope}
                    value={texts[i.name] ?? ""}
                    onChange={(v) => setTexts((t) => ({ ...t, [i.name]: v }))}
                  />
                ) : (
                  <Input
                    type={i.type === "number" ? "number" : "text"}
                    value={texts[i.name] ?? ""}
                    onChange={(e) => setTexts((t) => ({ ...t, [i.name]: e.target.value }))}
                  />
                )}
              </Field>
            ),
          )}
          <SwitchRow
            checked={dryRun}
            onCheckedChange={setDryRun}
            label={intl.formatMessage(m("automations.runDialog.dryRun"))}
            description={intl.formatMessage(m("automations.runDialog.dryRunHelp"))}
          />
        </div>
        <DialogFooter>
          <Button variant="outline" onClick={() => onOpenChange(false)}>
            {intl.formatMessage(m("automations.cancel"))}
          </Button>
          <Button onClick={submit} disabled={missing.length > 0}>
            <Play aria-hidden="true" />
            {intl.formatMessage(
              m(dryRun ? "automations.runDialog.startDry" : "automations.runDialog.start"),
            )}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

/**
 * A trigger, and for a webhook whether it has an address, with a way to
 * make one. The address itself is a credential, shown once to whoever
 * makes it.
 */
function TriggerItem({
  workflow,
  trigger,
  onAddress,
}: {
  workflow: Workflow;
  trigger: Trigger;
  onAddress?: () => void;
}) {
  const intl = useIntl();
  const format = useFormat();
  const next = workflow.status?.next?.find((n) => n.trigger === trigger.id);
  const made = Boolean(trigger.nonce);
  return (
    <li className="flex flex-col gap-2 rounded-lg border border-border bg-card p-4">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="flex flex-wrap items-center gap-2">
          <Badge variant="outline">
            {intl.formatMessage(m("automations.trigger.type"), { type: trigger.type })}
          </Badge>
          <span className="text-sm">{triggerText(intl, trigger)}</span>
        </span>
        <span className="font-mono text-muted-foreground text-xs">{trigger.id}</span>
      </div>
      {trigger.filter ? (
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("automations.trigger.filterText"), { filter: trigger.filter })}
        </p>
      ) : null}
      {next && !workflow.spec.disabled ? (
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("automations.trigger.next"), {
            when: format.dateTime(new Date(next.at)),
          })}
        </p>
      ) : null}
      {trigger.type === "webhook" ? (
        <div className="flex flex-col gap-2">
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(
              m(made ? "automations.trigger.addressMade" : "automations.trigger.noAddress"),
            )}
          </p>
          {onAddress ? (
            <div>
              <Button variant="outline" size="sm" onClick={onAddress}>
                <KeyRound aria-hidden="true" />
                {intl.formatMessage(
                  m(made ? "automations.trigger.newAddress" : "automations.trigger.makeAddress"),
                )}
              </Button>
            </div>
          ) : null}
        </div>
      ) : null}
    </li>
  );
}

/** A webhook's new address, shown this once, to copy before it's gone. */
function AddressDialog({
  shown,
  onDone,
}: {
  shown: { trigger: string; address: string } | null;
  onDone: () => void;
}) {
  const intl = useIntl();
  return (
    <Dialog
      open={shown !== null}
      onOpenChange={(open) => {
        if (!open) {
          onDone();
        }
      }}
    >
      <DialogContent>
        <DialogHeader>
          <DialogTitle>
            {intl.formatMessage(m("automations.address.title"), { trigger: shown?.trigger ?? "" })}
          </DialogTitle>
          <DialogDescription>
            {intl.formatMessage(m("automations.trigger.webhookHelp"))}
          </DialogDescription>
        </DialogHeader>
        <Alert tone="warning">{intl.formatMessage(m("automations.address.warning"))}</Alert>
        <div className="flex items-center gap-1">
          <Input
            readOnly
            value={shown?.address ?? ""}
            className="font-mono text-xs"
            onFocus={(e) => e.target.select()}
            aria-label={intl.formatMessage(m("automations.address.label"))}
          />
          <CopyButton
            text={shown?.address ?? ""}
            label={intl.formatMessage(m("automations.trigger.copy"))}
          />
        </div>
        <DialogFooter>
          <Button onClick={onDone}>{intl.formatMessage(m("automations.address.done"))}</Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

/** A workflow: what starts it, what it acts as, and its runs. */
function WorkflowScreen() {
  const intl = useIntl();
  const api = useApi();
  const format = useFormat();
  const allowed = usePermission();
  const navigate = useNavigate();
  const { workflowId } = useParams({ strict: false }) as { workflowId: string };
  const { kind, workflow, data, isPending, error, refetch } = useWorkflow(workflowId);
  useShowOnScreen(kind && data ? { kind: kind.name, resource: data } : null);
  const runs = useRuns({ workflow: workflowId, limit: 50 });
  const { session } = useSession();
  const me = session?.user.id ?? "";
  const named = workflow?.spec.identity?.owner;
  const ownerName = usePersonName(named && named !== me ? named : undefined) ?? "";
  const [running, setRunning] = useState(false);
  const [shown, setShown] = useState<{ trigger: string; address: string } | null>(null);
  const change = useChange();
  // A run's ID is known only once the action has finished, so its dialog
  // stays open to link to it.
  const starting = useChange({
    renderOutput: (applied) => {
      const run = startedRun(applied);
      return run ? (
        <Button asChild variant="outline">
          <Link to={paths.run(workflowId, run)}>
            {intl.formatMessage(m("automations.workflow.openRun"))}
          </Link>
        </Button>
      ) : null;
    },
  });
  const removal = useChange({ onApplied: () => void navigate({ to: paths.workflows }) });

  const can = (op: string) => allowed(`${kindNames.workflow}.${op}`);
  const body = (() => {
    if (!workflow || !kind) {
      return null;
    }
    const spec = workflow.spec;
    const run = (inputs: Record<string, unknown>, dryRun: boolean) => {
      setRunning(false);
      starting.start(
        intl.formatMessage(
          m(dryRun ? "automations.workflow.dryRunTitle" : "automations.workflow.runTitle"),
          {
            name: spec.name,
          },
        ),
        undefined,
        {
          send: (options) => runAction(api, kind, workflow.id, "run", { inputs, dryRun }, options),
        },
      );
    };
    const pause = () =>
      change.start(
        intl.formatMessage(
          m(spec.disabled ? "automations.workflow.resumeTitle" : "automations.workflow.pauseTitle"),
          { name: spec.name },
        ),
        undefined,
        {
          send: (options) =>
            updateResource(
              api,
              kind,
              workflow.id,
              { spec: { ...spec, disabled: !spec.disabled }, revision: workflow.revision },
              options,
            ),
        },
      );
    // The address is in the answer of the applied change alone, so the
    // change is sent again to apply it rather than applied from its preview.
    const address = (trigger: Trigger) =>
      change.start(
        intl.formatMessage(
          m(
            trigger.nonce
              ? "automations.workflow.newAddressTitle"
              : "automations.workflow.addressTitle",
          ),
          { trigger: trigger.id },
        ),
        intl.formatMessage(
          m(
            trigger.nonce
              ? "automations.workflow.newAddressDescription"
              : "automations.workflow.addressDescription",
          ),
        ),
        {
          send: async (options) => {
            const out = await makeWebhookAddress(
              api,
              workflow.id,
              trigger.id,
              options.dryRun === true,
            );
            if (!options.dryRun && out.url) {
              setShown({
                trigger: trigger.id,
                address: out.url.startsWith("/") ? `${window.location.origin}${out.url}` : out.url,
              });
            }
            return out.changeSet as unknown as ChangeSet;
          },
          carriesSecrets: true,
        },
      );
    const remove = () =>
      removal.start(
        intl.formatMessage(m("automations.workflow.deleteTitle"), { name: spec.name }),
        intl.formatMessage(m("automations.workflow.deleteDescription")),
        { send: (options) => deleteResource(api, kind, workflow.id, workflow.revision, options) },
        { confirmText: spec.name },
      );
    const exportYAML = () =>
      exportWorkflow(api, workflow.id).then(
        (file) => download(file.filename, file.yaml),
        () => toast.error(intl.formatMessage(m("automations.workflow.exportFailed"))),
      );
    const permissions = spec.identity?.permissions ?? [];
    const owner = spec.identity?.owner ?? "";
    return (
      <div className="mx-auto flex max-w-4xl flex-col gap-8">
        <header className="flex flex-col gap-3">
          <BackLink to={paths.workflows}>{intl.formatMessage(m("automations.back"))}</BackLink>
          <div className="flex flex-wrap items-start justify-between gap-4">
            <div className="flex min-w-0 flex-col gap-1">
              <h1 className="flex flex-wrap items-center gap-2 font-semibold text-2xl">
                {spec.name}
                <WorkflowStateBadge workflow={workflow} />
              </h1>
              {spec.description ? (
                <p className="text-muted-foreground">{spec.description}</p>
              ) : null}
              {workflow.status?.message ? (
                <p className="text-muted-foreground text-sm">{codedText(intl, workflow.status)}</p>
              ) : null}
            </div>
            <div className="flex flex-wrap items-center gap-2">
              {can("update") ? (
                <Button asChild variant="outline">
                  <Link to={paths.editWorkflow(workflow.id)}>
                    <Pencil aria-hidden="true" />
                    {intl.formatMessage(m("automations.workflow.edit"))}
                  </Link>
                </Button>
              ) : null}
              {can("run") ? (
                <Button
                  aria-haspopup="dialog"
                  onClick={() => setRunning(true)}
                  disabled={Boolean(spec.disabled)}
                >
                  <Play aria-hidden="true" />
                  {intl.formatMessage(m("automations.workflow.run"))}
                </Button>
              ) : null}
            </div>
          </div>
        </header>

        <dl className="grid gap-4 rounded-lg border border-border bg-card p-4 sm:grid-cols-3">
          <Fact label={intl.formatMessage(m("automations.workflow.steps"))}>
            {intl.formatMessage(m("automations.list.steps"), { steps: spec.steps?.length ?? 0 })}
          </Fact>
          <Fact label={intl.formatMessage(m("automations.workflow.identity"))}>
            {permissions.length > 0
              ? permissions.join(", ")
              : intl.formatMessage(m("automations.workflow.readOnly"))}
          </Fact>
          <Fact label={intl.formatMessage(m("automations.workflow.responsible"))}>
            {owner === ""
              ? intl.formatMessage(m("automations.workflow.responsibleNobody"))
              : owner === me
                ? intl.formatMessage(m("automations.workflow.responsibleYou"))
                : ownerName}
          </Fact>
          <Fact label={intl.formatMessage(m("automations.workflow.concurrency"))}>
            {intl.formatMessage(m("automations.workflow.concurrencyText"), {
              limit: spec.concurrency?.limit || 1,
              busy: spec.concurrency?.whenBusy || "queue",
            })}
          </Fact>
          <Fact label={intl.formatMessage(m("automations.workflow.timeout"))}>
            <Duration seconds={(spec.timeoutMinutes || 1440) * 60} />
          </Fact>
          <Fact label={intl.formatMessage(m("automations.workflow.onFailure"))}>
            {(spec.onFailure ?? []).length > 0
              ? (spec.onFailure ?? []).map((r) => r.email ?? r.person ?? r.channel).join(", ")
              : intl.formatMessage(m("automations.workflow.nobody"))}
          </Fact>
          <Fact label={intl.formatMessage(m("automations.workflow.updated"))}>
            <When time={workflow.updatedAt ?? workflow.createdAt} />
          </Fact>
        </dl>

        <Section
          title={intl.formatMessage(m("automations.workflow.triggers"))}
          description={intl.formatMessage(m("automations.workflow.triggersHelp"))}
        >
          <ul className="flex flex-col gap-2">
            {(spec.triggers ?? []).map((t) => (
              <TriggerItem
                key={t.id}
                workflow={workflow}
                trigger={t}
                {...(t.type === "webhook" && can("update") ? { onAddress: () => address(t) } : {})}
              />
            ))}
          </ul>
        </Section>

        <Section
          title={intl.formatMessage(m("automations.workflow.runs"))}
          actions={
            <Button asChild variant="ghost" size="sm">
              <Link to={paths.runs}>{intl.formatMessage(m("automations.workflow.allRuns"))}</Link>
            </Button>
          }
        >
          {(runs.data ?? []).length === 0 ? (
            <EmptyState
              title={intl.formatMessage(m("automations.workflow.noRuns"))}
              description={intl.formatMessage(m("automations.workflow.noRunsHelp"))}
            />
          ) : (
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>{intl.formatMessage(m("automations.runs.state"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("automations.runs.trigger"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("automations.runs.started"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("automations.runs.step"))}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {(runs.data ?? []).map((r) => (
                  <TableRow key={r.id}>
                    <TableCell>
                      <Link
                        to={paths.run(workflow.id, r.id)}
                        className="focus-visible:focus-ring"
                        aria-label={intl.formatMessage(m("automations.runs.open"), { run: r.id })}
                      >
                        <RunStateBadge state={r.state} dryRun={r.dryRun ?? false} />
                      </Link>
                    </TableCell>
                    <TableCell>
                      {intl.formatMessage(m("automations.trigger.type"), { type: r.trigger.type })}
                    </TableCell>
                    <TableCell>
                      <time dateTime={r.queued}>{format.dateTime(new Date(r.queued))}</time>
                    </TableCell>
                    <TableCell className="font-mono text-xs">{r.step ?? ""}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          )}
        </Section>

        <Section title={intl.formatMessage(m("automations.workflow.more"))}>
          <div className="flex flex-wrap gap-2">
            <Button variant="outline" onClick={() => void exportYAML()}>
              <Download aria-hidden="true" />
              {intl.formatMessage(m("automations.workflow.export"))}
            </Button>
            {can("update") ? (
              <Button variant="outline" onClick={pause}>
                {spec.disabled ? <Play aria-hidden="true" /> : <Pause aria-hidden="true" />}
                {intl.formatMessage(
                  m(spec.disabled ? "automations.workflow.resume" : "automations.workflow.pause"),
                )}
              </Button>
            ) : null}
            {can("delete") ? (
              <Button variant="destructive" onClick={remove}>
                <Trash2 aria-hidden="true" />
                {intl.formatMessage(m("automations.workflow.delete"))}
              </Button>
            ) : null}
          </div>
        </Section>
        {running ? (
          <RunDialog workflow={workflow} open={running} onOpenChange={setRunning} onRun={run} />
        ) : null}
      </div>
    );
  })();

  return (
    <Gate
      pending={isPending}
      error={error}
      failed={intl.formatMessage(m("automations.workflow.failed"))}
      onRetry={() => void refetch()}
    >
      {body}
      {change.dialog}
      {starting.dialog}
      {removal.dialog}
      <AddressDialog shown={shown} onDone={() => setShown(null)} />
    </Gate>
  );
}

export default withScreenMessages(WorkflowScreen);
