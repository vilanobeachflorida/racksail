import { ArrowDown, ArrowUp, Filter, Plus, Trash2 } from "lucide-react";
import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { createResource, updateResource } from "@/app/screens/resources/api";
import type { Resource } from "@/app/screens/resources/kinds";
import { PhaseBadge } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { Checkbox, Switch } from "@/design/components/ui/choice";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/design/components/ui/dialog";
import { Field, Label } from "@/design/components/ui/field";
import { Input, Textarea } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { type FilterRule, type FilterSpec, kinds, type MailFilter, type MailMailbox } from "./api";
import { ChoiceField, TextField } from "./forms";
import { useFilters } from "./hooks";
import { t } from "./messages";
import { phaseOf, useKind, useMailActions, useMailFlow } from "./parts";

const fields = ["from", "to", "subject", "header", "size", "any"] as const;
const textMatches = ["contains", "is", "matches"] as const;
const sizeMatches = ["over", "under"] as const;
const ruleActions = ["move", "copy", "redirect", "discard", "flag", "read", "reject"] as const;

type RuleField = FilterRule["field"];
type Action = FilterRule["action"];

const newRule = (): FilterRule => ({
  field: "from",
  match: "contains",
  value: "",
  action: "move",
  target: "",
});

/** Whether a rule's action takes a target: a folder, an address or a message. */
function hasTarget(action: Action): boolean {
  return action === "move" || action === "copy" || action === "redirect" || action === "reject";
}

/** One rule of a filter: what is tested and what happens. */
function RuleEditor({
  rule,
  n,
  onChange,
  onRemove,
  onMove,
  first,
  last,
  problems,
}: {
  rule: FilterRule;
  n: number;
  onChange: (rule: FilterRule) => void;
  onRemove: () => void;
  onMove: (by: -1 | 1) => void;
  first: boolean;
  last: boolean;
  problems: Record<string, string>;
}) {
  const intl = useIntl();
  const at = (field: string) => problems[`rules[${n - 1}].${field}`];
  const matches = rule.field === "size" ? sizeMatches : textMatches;
  return (
    <fieldset className="flex flex-col gap-3 rounded-lg border border-border p-3">
      <legend className="px-1 font-medium text-sm">
        {intl.formatMessage(t("mail.filter.rule"), { n })}
      </legend>
      <div className="grid gap-3 sm:grid-cols-3">
        <Field label={intl.formatMessage(t("mail.filter.field"))} error={at("field")}>
          {(control) => (
            <Select
              value={rule.field}
              onValueChange={(v) => {
                const field = v as RuleField;
                const match = field === "size" ? "over" : field === "any" ? undefined : "contains";
                onChange({
                  ...rule,
                  field,
                  ...(match ? { match } : { match: undefined, value: "" }),
                });
              }}
            >
              <SelectTrigger {...control}>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {fields.map((f) => (
                  <SelectItem key={f} value={f}>
                    {intl.formatMessage(t("mail.filter.fieldName"), { field: f })}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          )}
        </Field>
        {rule.field === "header" ? (
          <Field label={intl.formatMessage(t("mail.filter.header"))} error={at("header")}>
            <Input
              value={rule.header ?? ""}
              onChange={(e) => onChange({ ...rule, header: e.target.value })}
              placeholder={intl.formatMessage(t("mail.placeholder.header"))}
              spellCheck={false}
            />
          </Field>
        ) : null}
        {rule.field !== "any" ? (
          <Field label={intl.formatMessage(t("mail.filter.match"))} error={at("match")}>
            {(control) => (
              <Select
                value={rule.match ?? matches[0]}
                onValueChange={(v) => onChange({ ...rule, match: v as FilterRule["match"] })}
              >
                <SelectTrigger {...control}>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {matches.map((m) => (
                    <SelectItem key={m} value={m}>
                      {intl.formatMessage(t("mail.filter.matchName"), { match: m })}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            )}
          </Field>
        ) : null}
        {rule.field !== "any" ? (
          <Field
            label={intl.formatMessage(
              rule.field === "size" ? t("mail.filter.sizeKB") : t("mail.filter.value"),
            )}
            error={at("value")}
          >
            <Input
              value={rule.value ?? ""}
              onChange={(e) => onChange({ ...rule, value: e.target.value })}
              inputMode={rule.field === "size" ? "numeric" : "text"}
              spellCheck={false}
            />
          </Field>
        ) : null}
      </div>
      <div className="grid gap-3 sm:grid-cols-3">
        <Field label={intl.formatMessage(t("mail.filter.action"))} error={at("action")}>
          {(control) => (
            <Select
              value={rule.action}
              onValueChange={(v) => onChange({ ...rule, action: v as Action, target: "" })}
            >
              <SelectTrigger {...control}>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {ruleActions.map((a) => (
                  <SelectItem key={a} value={a}>
                    {intl.formatMessage(t("mail.filter.actionName"), { action: a })}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          )}
        </Field>
        {hasTarget(rule.action) ? (
          <Field
            label={intl.formatMessage(t("mail.filter.target"), { action: rule.action })}
            error={at("target")}
            className="sm:col-span-2"
          >
            <Input
              value={rule.target ?? ""}
              onChange={(e) => onChange({ ...rule, target: e.target.value })}
              spellCheck={rule.action === "reject"}
            />
          </Field>
        ) : null}
      </div>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <Checkbox
            id={`mail-rule-stop-${n}`}
            checked={rule.stop === true}
            onCheckedChange={(v) => onChange({ ...rule, stop: v === true })}
          />
          <Label htmlFor={`mail-rule-stop-${n}`}>{intl.formatMessage(t("mail.filter.stop"))}</Label>
        </div>
        <div className="flex gap-1">
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            disabled={first}
            aria-label={intl.formatMessage(t("mail.filter.up"), { n })}
            onClick={() => onMove(-1)}
          >
            <ArrowUp aria-hidden="true" />
          </Button>
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            disabled={last}
            aria-label={intl.formatMessage(t("mail.filter.down"), { n })}
            onClick={() => onMove(1)}
          >
            <ArrowDown aria-hidden="true" />
          </Button>
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-label={intl.formatMessage(t("mail.filter.removeRule"), { n })}
            onClick={onRemove}
          >
            <Trash2 aria-hidden="true" />
          </Button>
        </div>
      </div>
    </fieldset>
  );
}

/** A filter's rules as the panel keeps them: the fields each test and action take. */
function cleanRule(r: FilterRule): FilterRule {
  return {
    field: r.field,
    action: r.action,
    ...(r.field === "header" ? { header: (r.header ?? "").trim() } : {}),
    ...(r.field !== "any" ? { match: r.match ?? "contains", value: (r.value ?? "").trim() } : {}),
    ...(hasTarget(r.action) ? { target: (r.target ?? "").trim() } : {}),
    ...(r.stop ? { stop: true } : {}),
  };
}

/**
 * A new filter for a mailbox, or new settings for one: its rules, or a
 * Sieve script of its own, previewed before they apply.
 */
export function FilterEditor({
  mailbox,
  filter,
  open,
  onOpenChange,
}: {
  mailbox: MailMailbox;
  filter?: MailFilter;
  open: boolean;
  onOpenChange: (open: boolean) => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const kind = useKind(kinds.filter);
  const [name, setName] = useState(filter?.spec.name ?? "");
  const [mode, setMode] = useState<"rules" | "script">(filter?.spec.script ? "script" : "rules");
  const [rules, setRules] = useState<FilterRule[]>(
    filter?.spec.rules?.length ? filter.spec.rules : [newRule()],
  );
  const [script, setScript] = useState(filter?.spec.script ?? "");
  const [order, setOrder] = useState(String(filter?.spec.order ?? ""));
  const flow = useMailFlow({ onApplied: () => onOpenChange(false) });
  const p = flow.problems;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!kind) {
      return;
    }
    const n = Number(order);
    const spec: FilterSpec = {
      mailbox: mailbox.id,
      name: name.trim(),
      ...(filter?.spec.disabled ? { disabled: true } : {}),
      ...(order.trim() !== "" && Number.isInteger(n) ? { order: n } : {}),
      ...(mode === "script" ? { script } : { rules: rules.map(cleanRule) }),
    };
    void flow.preview(
      intl.formatMessage(filter ? t("mail.filter.reviewUpdate") : t("mail.filter.reviewCreate"), {
        name: spec.name,
        address: mailbox.spec.address,
      }),
      {
        send: (options) =>
          filter
            ? updateResource(api, kind, filter.id, { spec, revision: filter.revision }, options)
            : createResource(api, kind, { spec, scope: mailbox.scope }, options),
      },
    );
  };
  const move = (i: number, by: -1 | 1) => {
    const next = [...rules];
    const [r] = next.splice(i, 1);
    if (r) {
      next.splice(i + by, 0, r);
      setRules(next);
    }
  };
  return (
    <>
      <Dialog open={open} onOpenChange={onOpenChange}>
        <DialogContent className="max-w-3xl">
          <DialogHeader>
            <DialogTitle>
              {intl.formatMessage(filter ? t("mail.filter.edit") : t("mail.filter.new"))}
            </DialogTitle>
            <DialogDescription>
              {intl.formatMessage(t("mail.filter.editorHelp"), { address: mailbox.spec.address })}
            </DialogDescription>
          </DialogHeader>
          <form
            onSubmit={submit}
            className="flex max-h-[70vh] flex-col gap-4 overflow-y-auto"
            noValidate
          >
            <div className="grid gap-4 sm:grid-cols-[2fr_1fr]">
              <TextField
                label={intl.formatMessage(t("mail.filter.name"))}
                value={name}
                onChange={setName}
                error={p.name}
                required
                placeholder={intl.formatMessage(t("mail.filter.namePlaceholder"))}
              />
              <TextField
                label={intl.formatMessage(t("mail.filter.order"))}
                description={intl.formatMessage(t("mail.filter.orderHelp"))}
                value={order}
                onChange={setOrder}
                error={p.order}
                inputMode="numeric"
              />
            </div>
            <ChoiceField
              name="mail-filter-mode"
              label={intl.formatMessage(t("mail.filter.mode"))}
              value={mode}
              onChange={setMode}
              options={[
                { value: "rules", label: intl.formatMessage(t("mail.filter.modeRules")) },
                {
                  value: "script",
                  label: intl.formatMessage(t("mail.filter.modeScript")),
                  description: intl.formatMessage(t("mail.filter.modeScriptHelp")),
                },
              ]}
            />
            {mode === "rules" ? (
              <div className="flex flex-col gap-3">
                {rules.map((r, i) => (
                  <RuleEditor
                    // Rules are edited in place, so their position tells them apart.
                    // biome-ignore lint/suspicious/noArrayIndexKey: rules are positions in the list
                    key={i}
                    rule={r}
                    n={i + 1}
                    first={i === 0}
                    last={i === rules.length - 1}
                    problems={p}
                    onChange={(next) => setRules(rules.map((x, j) => (j === i ? next : x)))}
                    onRemove={() => setRules(rules.filter((_, j) => j !== i))}
                    onMove={(by) => move(i, by)}
                  />
                ))}
                {p.rules ? (
                  <p className="text-danger text-xs" role="alert">
                    {p.rules}
                  </p>
                ) : null}
                <Button
                  type="button"
                  variant="outline"
                  size="sm"
                  className="self-start"
                  disabled={rules.length >= 100}
                  onClick={() => setRules([...rules, newRule()])}
                >
                  <Plus aria-hidden="true" />
                  {intl.formatMessage(t("mail.filter.addRule"))}
                </Button>
              </div>
            ) : (
              <Field
                label={intl.formatMessage(t("mail.filter.script"))}
                description={intl.formatMessage(t("mail.filter.scriptHelp"))}
                error={p.script}
              >
                <Textarea
                  value={script}
                  onChange={(e) => setScript(e.target.value)}
                  className="min-h-48 font-mono text-xs"
                  spellCheck={false}
                />
              </Field>
            )}
            <DialogFooter>
              <Button type="button" variant="outline" onClick={() => onOpenChange(false)}>
                {intl.formatMessage(t("mail.form.cancel"))}
              </Button>
              <Button type="submit" busy={flow.busy} disabled={!kind}>
                {intl.formatMessage(t("mail.form.review"))}
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>
      {flow.dialog}
    </>
  );
}

/** A filter's rules, in a few words each. */
export function FilterSummary({ filter }: { filter: MailFilter }) {
  const intl = useIntl();
  if (filter.spec.script) {
    return (
      <span className="text-muted-foreground text-sm">
        {intl.formatMessage(t("mail.filter.ownScript"))}
      </span>
    );
  }
  return (
    <ul className="flex flex-col gap-0.5 text-sm">
      {(filter.spec.rules ?? []).map((r, i) => (
        // biome-ignore lint/suspicious/noArrayIndexKey: rules are positions in the list
        <li key={i} className="break-words">
          {intl.formatMessage(t("mail.filter.summary"), {
            field: r.field,
            header: r.header ?? "",
            match: r.match ?? "",
            value: r.value ?? "",
            action: r.action,
            target: r.target ?? "",
          })}
        </li>
      ))}
    </ul>
  );
}

/** A mailbox's filters, in the order they run, to add to, change, turn off and remove. */
export function FiltersView({
  mailbox,
  adding,
  onEditorClosed,
}: {
  mailbox: MailMailbox;
  /** Opens with a new filter's form. */
  adding?: boolean;
  onEditorClosed?: () => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const kind = useKind(kinds.filter);
  const scope = mailbox.scope.id ? `account:${mailbox.scope.id}` : undefined;
  const filters = useFilters({ ...(scope ? { scope } : {}), mailbox: mailbox.id });
  const actions = useMailActions();
  const flow = useMailFlow();
  const [editing, setEditing] = useState<MailFilter | "new" | null>(adding ? "new" : null);
  const list = [...(filters.data ?? [])].sort(
    (a, b) => (a.spec.order ?? 0) - (b.spec.order ?? 0) || a.id.localeCompare(b.id),
  );
  const toggle = (f: MailFilter, on: boolean) => {
    if (!kind) {
      return;
    }
    const spec = { ...f.spec, disabled: !on };
    void flow.preview(
      intl.formatMessage(on ? t("mail.filter.turnOn") : t("mail.filter.turnOff"), {
        name: f.spec.name,
      }),
      {
        send: (options) => updateResource(api, kind, f.id, { spec, revision: f.revision }, options),
      },
    );
  };
  return (
    <div className="flex flex-col gap-4">
      {allowed(`${kinds.filter}.create`) ? (
        <Button aria-haspopup="dialog" className="self-start" onClick={() => setEditing("new")}>
          <Plus aria-hidden="true" />
          {intl.formatMessage(t("mail.filter.new"))}
        </Button>
      ) : null}
      {filters.isPending ? (
        <Skeleton className="h-24 w-full" />
      ) : filters.isError ? (
        <ErrorState
          title={intl.formatMessage(t("mail.filters.loadFailed"))}
          error={filters.error}
          onRetry={() => void filters.refetch()}
        />
      ) : list.length === 0 ? (
        <EmptyState
          icon={Filter}
          title={intl.formatMessage(t("mail.filters.empty"))}
          description={intl.formatMessage(t("mail.filters.emptyHelp"))}
        />
      ) : (
        <ul className="flex flex-col divide-y divide-border rounded-lg border border-border bg-card">
          {list.map((f) => (
            <li key={f.id} className="flex flex-wrap items-start justify-between gap-3 p-4">
              <div className="flex min-w-0 flex-1 flex-col gap-1">
                <span className="flex flex-wrap items-center gap-3">
                  <span className="font-medium">{f.spec.name}</span>
                  <PhaseBadge phase={phaseOf(f)} />
                </span>
                <FilterSummary filter={f} />
              </div>
              <div className="flex flex-wrap items-center gap-2">
                {allowed(`${kinds.filter}.update`) ? (
                  <>
                    <div className="flex items-center gap-2">
                      <Switch
                        id={`mail-filter-on-${f.id}`}
                        checked={!f.spec.disabled}
                        onCheckedChange={(on) => toggle(f, on)}
                      />
                      <Label htmlFor={`mail-filter-on-${f.id}`}>
                        {intl.formatMessage(t("mail.filter.runs"))}
                      </Label>
                    </div>
                    <Button
                      aria-haspopup="dialog"
                      size="sm"
                      variant="outline"
                      onClick={() => setEditing(f)}
                    >
                      {intl.formatMessage(t("mail.common.change"))}
                    </Button>
                  </>
                ) : null}
                {allowed(`${kinds.filter}.delete`) ? (
                  <Button
                    size="sm"
                    variant="ghost"
                    aria-label={intl.formatMessage(t("mail.filter.remove"), { name: f.spec.name })}
                    onClick={() => actions.launch(kinds.filter, f as unknown as Resource)}
                  >
                    <Trash2 aria-hidden="true" />
                  </Button>
                ) : null}
              </div>
            </li>
          ))}
        </ul>
      )}
      {editing ? (
        <FilterEditor
          key={editing === "new" ? "new" : editing.id}
          mailbox={mailbox}
          {...(editing === "new" ? {} : { filter: editing })}
          open
          onOpenChange={(open) => {
            if (!open) {
              setEditing(null);
              onEditorClosed?.();
            }
          }}
        />
      ) : null}
      {actions.dialog}
      {flow.dialog}
    </div>
  );
}
