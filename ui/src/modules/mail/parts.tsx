import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { ArrowLeft, AtSign, Check, Copy, Inbox, Plus } from "lucide-react";
import { type ReactNode, useCallback, useEffect, useState } from "react";
import { type IntlShape, useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { type ChangeRequest, useChangeFlow } from "@/app/screens/changes/flow";
import { useResourceChanges } from "@/app/screens/resources/actions";
import type { Kind, Phase, Resource } from "@/app/screens/resources/kinds";
import { useKindLabels } from "@/app/screens/resources/labels";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Checkbox } from "@/design/components/ui/choice";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogHeader,
  DialogTitle,
} from "@/design/components/ui/dialog";
import { Badge, Progress } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { ApiError, type Problem } from "@/lib/api/client";
import type { ChangeSet } from "@/lib/changes";
import { errorMessageId } from "@/lib/errors";
import { useFormat } from "@/lib/format";
import type { MailDomain, MailMailbox, MessageView, QueuedMessage } from "./api";
import { kinds } from "./api";
import { useMailKinds } from "./hooks";
import { t } from "./messages";

/** A link back to where a screen came from. */
export function BackLink({ to, label }: { to: string; label: string }) {
  return (
    <Link
      activeOptions={{ exact: true }}
      to={to}
      className="inline-flex items-center gap-1 self-start rounded-md text-muted-foreground text-sm hover:text-foreground focus-visible:focus-ring"
    >
      <ArrowLeft className="size-4 rtl:rotate-180" aria-hidden="true" />
      {label}
    </Link>
  );
}

/** A mail screen: where it belongs, its heading, what it is for, and what it does. */
export function MailPage({
  title,
  description,
  actions,
  back,
  children,
}: {
  title: ReactNode;
  description?: ReactNode;
  actions?: ReactNode;
  /** Where the screen came from, such as the list a resource is in. */
  back?: { to: string; label: string };
  children: ReactNode;
}) {
  return (
    <div className="mx-auto flex max-w-6xl flex-col gap-6">
      {back ? <BackLink to={back.to} label={back.label} /> : null}
      <div className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex min-w-0 max-w-3xl flex-col gap-1">
          <h1 className="break-words font-semibold text-2xl">{title}</h1>
          {description ? <p className="text-muted-foreground">{description}</p> : null}
        </div>
        {actions ? <div className="flex flex-wrap gap-2">{actions}</div> : null}
      </div>
      {children}
    </div>
  );
}

/** A part of a screen, as a card with a heading. */
export function Section({
  title,
  description,
  actions,
  children,
  className,
}: {
  title: ReactNode;
  description?: ReactNode;
  actions?: ReactNode;
  children?: ReactNode;
  className?: string;
}) {
  return (
    <Card className={className}>
      <CardHeader className="flex flex-row flex-wrap items-start justify-between gap-3">
        <div className="flex min-w-0 flex-col gap-1">
          <CardTitle>{title}</CardTitle>
          {description ? <CardDescription>{description}</CardDescription> : null}
        </div>
        {actions ? <div className="flex flex-wrap gap-2">{actions}</div> : null}
      </CardHeader>
      {children ? <CardContent className="flex flex-col gap-4">{children}</CardContent> : null}
    </Card>
  );
}

/** What a list of the module's shows while it loads. */
export function ListSkeleton() {
  return (
    <div className="flex flex-col gap-2" aria-busy="true">
      <Skeleton className="h-10 w-full" />
      <Skeleton className="h-10 w-full" />
      <Skeleton className="h-10 w-full" />
    </div>
  );
}

/** What the screens show before any mail domain exists. */
export function NoDomains() {
  const intl = useIntl();
  const allowed = usePermission();
  return (
    <EmptyState
      icon={AtSign}
      title={intl.formatMessage(t("mail.domains.empty"))}
      description={intl.formatMessage(t("mail.domains.emptyHelp"))}
      action={
        allowed(`${kinds.domain}.create`) ? (
          <Button asChild>
            <Link to="/mail/domains/new">
              <Plus aria-hidden="true" />
              {intl.formatMessage(t("mail.domains.add"))}
            </Link>
          </Button>
        ) : undefined
      }
    />
  );
}

/** What screens about mailboxes show before any mailbox exists. */
export function NoMailboxes() {
  const intl = useIntl();
  const allowed = usePermission();
  return (
    <EmptyState
      icon={Inbox}
      title={intl.formatMessage(t("mail.mailboxes.empty"))}
      description={intl.formatMessage(t("mail.mailboxes.emptyHelp"))}
      action={
        allowed(`${kinds.mailbox}.create`) ? (
          <Button asChild>
            <Link to="/mail/mailboxes/new">
              <Plus aria-hidden="true" />
              {intl.formatMessage(t("mail.mailboxes.add"))}
            </Link>
          </Button>
        ) : undefined
      }
    />
  );
}

type FieldProblem = NonNullable<Problem["errors"]>[number];

/** A field's problem in the reader's language: its code's words, or the server's English. */
function problemText(intl: IntlShape, p: FieldProblem): string {
  const id = errorMessageId(p.code);
  if (!Object.hasOwn(intl.messages, id)) {
    return p.message ?? "";
  }
  const values: Record<string, string> = {};
  for (const [k, v] of Object.entries(p.params ?? {})) {
    values[k] = typeof v === "string" ? v : JSON.stringify(v);
  }
  return intl.formatMessage({ id }, values);
}

/** The problems the panel found with a form's fields, by the field's path in the spec or the secrets. */
export function fieldProblems(
  intl: IntlShape,
  error: unknown,
): { fields: Record<string, string>; other: boolean } {
  const fields: Record<string, string> = {};
  if (!(error instanceof ApiError) || !error.problem.errors?.length) {
    return { fields, other: true };
  }
  let other = false;
  for (const p of error.problem.errors as FieldProblem[]) {
    const location = (p.location ?? "").replace(/^body\./, "").replace(/^changes\[\d+\]\./, "");
    const path = location.replace(/^(spec|secrets|input)\./, "");
    if (path === location && !location.startsWith("scope")) {
      other = true;
      continue;
    }
    const key = location.startsWith("scope") ? "scope" : path;
    fields[key] ??= problemText(intl, p);
  }
  return { fields, other };
}

/** Whether a problem's path is a field's or that of something in it, such as a list's line. */
function within(path: string, field: string): boolean {
  return path === field || path.startsWith(`${field}.`) || path.startsWith(`${field}[`);
}

/** The panel's problem with a field, or with something in it, such as one of a list's lines. */
export function problemAt(
  problems: Readonly<Record<string, string>>,
  field: string,
): string | undefined {
  return problems[field] ?? Object.entries(problems).find(([path]) => within(path, field))?.[1];
}

/**
 * Whether a form's Advanced section is open. People open and close it, and
 * it opens by itself when the panel's problems are with fields in it, which
 * it would hide otherwise. The fields are a constant of the form's.
 */
export function useAdvanced(
  problems: Readonly<Record<string, string>>,
  fields: readonly string[],
): [boolean, (open: boolean) => void] {
  const [open, setOpen] = useState(false);
  useEffect(() => {
    if (Object.keys(problems).some((path) => fields.some((field) => within(path, field)))) {
      setOpen(true);
    }
  }, [problems, fields]);
  return [open, setOpen];
}

/**
 * A change a form makes, through the preview: a dry run first, then
 * applying what it showed. Problems with the form's fields come back for
 * the form to show under them; anything else shows in the dialog.
 */
export function useMailFlow({ onApplied }: { onApplied?: (applied: ChangeSet) => void } = {}) {
  const intl = useIntl();
  const queryClient = useQueryClient();
  const labels = useKindLabels();
  const [open, setOpen] = useState(false);
  const [title, setTitle] = useState("");
  const [problems, setProblems] = useState<Record<string, string>>({});
  const flow = useChangeFlow({
    onApplied: (applied) => {
      void queryClient.invalidateQueries({ queryKey: ["mail"] });
      onApplied?.(applied);
    },
  });
  const preview = useCallback(
    async (what: string, request: ChangeRequest): Promise<boolean> => {
      setTitle(what);
      setProblems({});
      setOpen(true);
      try {
        await flow.preview(request);
        return true;
      } catch (error) {
        const placed = fieldProblems(intl, error);
        if (!placed.other) {
          // The form shows what its fields need; the dialog has nothing to add.
          setOpen(false);
          flow.reset();
          setProblems(placed.fields);
        }
        return false;
      }
    },
    [flow, intl],
  );
  const dialog = (
    <ChangeDialog
      open={open}
      onOpenChange={setOpen}
      title={title}
      flow={flow}
      kindLabel={labels.kind}
      resourceName={labels.resourceName}
    />
  );
  return { preview, dialog, problems, busy: flow.state.step === "previewing" };
}

/**
 * Runs a kind's actions, or deletes, on resources of the module, through
 * the panel's own launcher: an action's input first when it takes one,
 * the preview, applying it, and for actions someone waits for their result.
 */
export function useMailActions() {
  const changes = useResourceChanges();
  const mailKinds = useMailKinds();
  const allowed = usePermission();
  const launch = useCallback(
    (
      kind: string,
      resource: Resource | readonly Resource[],
      action?: string,
      onApplied?: (applied: ChangeSet) => void,
    ) => {
      const k = mailKinds[kind];
      if (!k) {
        return;
      }
      const found = action ? (k.actions ?? []).find((a) => a.name === action) : undefined;
      if (action && !found) {
        return;
      }
      changes.launch({
        kind: k,
        resources: Array.isArray(resource) ? [...resource] : [resource as Resource],
        ...(found ? { action: found } : {}),
        ...(onApplied ? { onApplied } : {}),
      });
    },
    [changes, mailKinds],
  );
  /** Whether the person may run an action, or delete with "delete". */
  const may = useCallback(
    (kind: string, operation: string) => allowed(`${kind}.${operation}`),
    [allowed],
  );
  return { launch, may, dialog: changes.dialog, kinds: mailKinds };
}

/** The kind a resource of the module is, as the panel describes it. */
export function useKind(name: string): Kind | undefined {
  return useMailKinds()[name];
}

const none = "-";

/** The choice of every domain, where a picker offers one. */
export const everyDomain = "*";

/** Picks one of the domains the person can see, or all of them when allLabel names that choice. */
export function DomainSelect({
  domains,
  value,
  onChange,
  label,
  className,
  allLabel,
  check,
}: {
  domains: readonly MailDomain[];
  value: string | undefined;
  onChange: (id: string) => void;
  label: string;
  className?: string;
  allLabel?: string;
  /** What's wrong with the choice, for a form that needs one. */
  check?: string | undefined;
}) {
  const intl = useIntl();
  return (
    <Field label={label} className={className ?? "max-w-sm"} check={check}>
      {(control) => (
        <Select value={value || none} onValueChange={(v) => v !== none && onChange(v)}>
          <SelectTrigger {...control}>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {allLabel ? (
              <SelectItem value={everyDomain}>{allLabel}</SelectItem>
            ) : (
              <SelectItem value={none} disabled>
                {intl.formatMessage(t("mail.common.chooseDomain"))}
              </SelectItem>
            )}
            {domains.map((d) => (
              <SelectItem key={d.id} value={d.id}>
                {d.spec.name}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      )}
    </Field>
  );
}

/** Picks one of the mailboxes the person can see. */
export function MailboxSelect({
  mailboxes,
  value,
  onChange,
  label,
  className,
}: {
  mailboxes: readonly MailMailbox[];
  value: string | undefined;
  onChange: (id: string) => void;
  label?: string;
  className?: string;
}) {
  const intl = useIntl();
  return (
    <Field
      label={label ?? intl.formatMessage(t("mail.common.mailbox"))}
      className={className ?? "max-w-sm"}
    >
      {(control) => (
        <Select value={value || none} onValueChange={(v) => v !== none && onChange(v)}>
          <SelectTrigger {...control}>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value={none} disabled>
              {intl.formatMessage(t("mail.common.chooseMailbox"))}
            </SelectItem>
            {mailboxes.map((b) => (
              <SelectItem key={b.id} value={b.id}>
                {b.spec.address}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      )}
    </Field>
  );
}

/** A copy button for a value, such as a DNS record's. */
export function CopyButton({ value, label }: { value: string; label: string }) {
  const intl = useIntl();
  const [copied, setCopied] = useState(false);
  return (
    <Button
      variant="ghost"
      size="icon-sm"
      aria-label={copied ? intl.formatMessage(t("mail.common.copied")) : label}
      title={label}
      onClick={() => {
        void navigator.clipboard?.writeText(value).then(() => {
          setCopied(true);
          setTimeout(() => setCopied(false), 2000);
        });
      }}
    >
      {copied ? <Check aria-hidden="true" /> : <Copy aria-hidden="true" />}
    </Button>
  );
}

/** How much a mailbox keeps of what it may keep. */
export function Usage({ used, quota }: { used: number; quota: number }) {
  const intl = useIntl();
  const f = useFormat();
  if (quota <= 0) {
    return (
      <span className="text-sm tabular-nums">
        {intl.formatMessage(t("mail.common.usedNoQuota"), {
          used: f.bytes(used, { binary: true }),
        })}
      </span>
    );
  }
  const share = Math.min(1, used / quota);
  const label = intl.formatMessage(t("mail.common.usedOf"), {
    used: f.bytes(used, { binary: true }),
    quota: f.bytes(quota, { binary: true }),
  });
  return (
    <span className="flex min-w-32 flex-col gap-1">
      <span className="text-sm tabular-nums">{label}</span>
      <Progress
        value={share * 100}
        aria-label={label}
        tone={share >= 0.95 ? "danger" : share >= 0.8 ? "warning" : "accent"}
      />
    </span>
  );
}

/** A resource's phase in words, for what the mail screens list. */
export function phaseOf(resource: { status?: unknown; deletedAt?: string }): Phase {
  if (resource.deletedAt) {
    return "deleting";
  }
  const phase = (resource.status as { phase?: Phase } | undefined)?.phase;
  return phase ?? "pending";
}

const queueStates = {
  active: { message: t("mail.queue.state.active"), variant: "info" },
  deferred: { message: t("mail.queue.state.deferred"), variant: "warning" },
  hold: { message: t("mail.queue.state.hold"), variant: "neutral" },
  incoming: { message: t("mail.queue.state.incoming"), variant: "neutral" },
  maildrop: { message: t("mail.queue.state.incoming"), variant: "neutral" },
} as const;

/** Where a message is in the queue. */
export function QueueBadge({ queue }: { queue: string }) {
  const intl = useIntl();
  const state = queueStates[queue as keyof typeof queueStates] ?? queueStates.incoming;
  return <Badge variant={state.variant}>{intl.formatMessage(state.message)}</Badge>;
}

/** Messages of the queue, with a box to select each and a way to read it. */
export function QueueTable({
  messages,
  selected,
  onSelect,
  onRead,
  label,
}: {
  messages: readonly QueuedMessage[];
  selected: ReadonlySet<string>;
  onSelect: (ids: ReadonlySet<string>) => void;
  onRead: (id: string) => void;
  label: string;
}) {
  const intl = useIntl();
  const f = useFormat();
  const all = messages.length > 0 && messages.every((msg) => selected.has(msg.id));
  const some = !all && messages.some((msg) => selected.has(msg.id));
  return (
    <Table aria-label={label}>
      <TableHeader>
        <TableRow>
          <TableHead className="w-10">
            <Checkbox
              checked={all ? true : some ? "indeterminate" : false}
              aria-label={intl.formatMessage(t("mail.queue.selectAll"))}
              onCheckedChange={(on) =>
                onSelect(new Set(on === true ? messages.map((msg) => msg.id) : []))
              }
            />
          </TableHead>
          <TableHead>{intl.formatMessage(t("mail.queue.column.state"))}</TableHead>
          <TableHead>{intl.formatMessage(t("mail.queue.column.sender"))}</TableHead>
          <TableHead>{intl.formatMessage(t("mail.queue.column.recipients"))}</TableHead>
          <TableHead>{intl.formatMessage(t("mail.queue.column.reason"))}</TableHead>
          <TableHead>{intl.formatMessage(t("mail.queue.column.arrived"))}</TableHead>
          <TableHead className="text-end">
            {intl.formatMessage(t("mail.queue.column.size"))}
          </TableHead>
          <TableHead className="text-end">
            <span className="sr-only">{intl.formatMessage(t("mail.queue.column.actions"))}</span>
          </TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {messages.map((msg) => {
          const reasons = [...new Set((msg.recipients ?? []).map((r) => r.reason).filter(Boolean))];
          return (
            <TableRow key={msg.id} data-state={selected.has(msg.id) ? "selected" : undefined}>
              <TableCell>
                <Checkbox
                  checked={selected.has(msg.id)}
                  aria-label={intl.formatMessage(t("mail.queue.select"), { id: msg.id })}
                  onCheckedChange={(on) => {
                    const next = new Set(selected);
                    if (on === true) {
                      next.add(msg.id);
                    } else {
                      next.delete(msg.id);
                    }
                    onSelect(next);
                  }}
                />
              </TableCell>
              <TableCell>
                <QueueBadge queue={msg.queue} />
              </TableCell>
              <TableCell className="break-all">
                {msg.sender || intl.formatMessage(t("mail.queue.bounce"))}
              </TableCell>
              <TableCell className="break-all">
                {(msg.recipients ?? []).map((r) => r.address).join(", ")}
              </TableCell>
              <TableCell className="max-w-80 text-muted-foreground text-sm">
                {reasons.map((r) => (
                  <span key={r} className="block">
                    {r}
                  </span>
                ))}
              </TableCell>
              <TableCell>
                <time dateTime={msg.arrived} title={f.dateTime(new Date(msg.arrived))}>
                  {f.relative(new Date(msg.arrived))}
                </time>
              </TableCell>
              <TableCell className="text-end tabular-nums">{f.bytes(msg.size)}</TableCell>
              <TableCell className="text-end">
                <Button variant="link" size="sm" onClick={() => onRead(msg.id)}>
                  {intl.formatMessage(t("mail.queue.read"), { id: msg.id })}
                </Button>
              </TableCell>
            </TableRow>
          );
        })}
      </TableBody>
    </Table>
  );
}

/** A queued or held message, read when the dialog opens. */
export function MessageDialog({
  id,
  load,
  onClose,
  actions,
}: {
  id: string | null;
  load: (id: string) => Promise<MessageView>;
  onClose: () => void;
  /** What can be done with the message, such as releasing it. */
  actions?: (message: MessageView) => ReactNode;
}) {
  const intl = useIntl();
  const message = useQuery({
    queryKey: ["mail", "message", id],
    queryFn: () => load(id ?? ""),
    enabled: id !== null,
  });
  const v = message.data;
  return (
    <Dialog open={id !== null} onOpenChange={(open) => !open && onClose()}>
      <DialogContent className="max-w-3xl">
        <DialogHeader>
          <DialogTitle className="break-words">
            {v?.subject || intl.formatMessage(t("mail.message.title"), { id: id ?? "" })}
          </DialogTitle>
          <DialogDescription>
            {intl.formatMessage(t("mail.message.queueId"), { id: id ?? "" })}
          </DialogDescription>
        </DialogHeader>
        {message.isPending ? (
          <Skeleton className="h-48 w-full" />
        ) : message.isError ? (
          <ErrorState
            title={intl.formatMessage(t("mail.message.loadFailed"))}
            error={message.error}
            onRetry={() => void message.refetch()}
          />
        ) : v ? (
          <div className="flex max-h-[70vh] flex-col gap-4 overflow-y-auto">
            <dl className="grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 text-sm">
              <dt className="text-muted-foreground">
                {intl.formatMessage(t("mail.message.from"))}
              </dt>
              <dd className="break-all">{v.from || v.sender}</dd>
              <dt className="text-muted-foreground">{intl.formatMessage(t("mail.message.to"))}</dt>
              <dd className="break-all">{(v.to ?? []).join(", ")}</dd>
              {v.spam ? (
                <>
                  <dt className="text-muted-foreground">
                    {intl.formatMessage(t("mail.message.spam"))}
                  </dt>
                  <dd className="flex flex-col gap-0.5 break-all">
                    {v.spam.action ? (
                      <span>
                        {intl.formatMessage(t("mail.message.spamAction"), {
                          action: v.spam.action.replaceAll(" ", "_"),
                        })}
                      </span>
                    ) : null}
                    {v.spam.score ? (
                      <span className="font-mono text-xs">{v.spam.score}</span>
                    ) : null}
                    {v.spam.symbols ? (
                      <span className="font-mono text-muted-foreground text-xs">
                        {v.spam.symbols}
                      </span>
                    ) : null}
                  </dd>
                </>
              ) : null}
            </dl>
            <section className="flex flex-col gap-1">
              <h3 className="font-medium text-sm">{intl.formatMessage(t("mail.message.text"))}</h3>
              <pre className="whitespace-pre-wrap break-words rounded-md bg-muted p-3 font-mono text-sm">
                {v.text || intl.formatMessage(t("mail.message.noText"))}
              </pre>
            </section>
            {(v.parts ?? []).length > 0 ? (
              <section className="flex flex-col gap-1">
                <h3 className="font-medium text-sm">
                  {intl.formatMessage(t("mail.message.attachments"))}
                </h3>
                <ul className="text-sm">
                  {(v.parts ?? []).map((p) => (
                    <li key={`${p.name}:${p.type}`}>
                      {p.name} <span className="text-muted-foreground">{p.type}</span>
                    </li>
                  ))}
                </ul>
              </section>
            ) : null}
            <details>
              <summary className="cursor-pointer rounded-sm font-medium text-sm focus-visible:focus-ring">
                {intl.formatMessage(t("mail.message.headers"))}
              </summary>
              <dl className="mt-2 grid grid-cols-[auto_1fr] gap-x-4 gap-y-1 font-mono text-xs">
                {(v.headers ?? []).map((h, i) => (
                  // Headers repeat, so their place tells them apart.
                  // biome-ignore lint/suspicious/noArrayIndexKey: headers keep their order
                  <div key={i} className="contents">
                    <dt className="text-muted-foreground">{h.name}</dt>
                    <dd className="break-all">{h.value}</dd>
                  </div>
                ))}
              </dl>
            </details>
            {actions ? <div className="flex flex-wrap justify-end gap-2">{actions(v)}</div> : null}
          </div>
        ) : null}
      </DialogContent>
    </Dialog>
  );
}
