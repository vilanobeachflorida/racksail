import { useNavigate, useParams } from "@tanstack/react-router";
import { ArrowDown, ArrowUp, Plus, Save, Trash2 } from "lucide-react";
import { createContext, type ReactNode, useCallback, useContext, useId, useState } from "react";
import { useIntl } from "react-intl";
import { useSession } from "@/app/identity/session";
import { useActiveModules, useRestsReady } from "@/app/modules";
import { createResource, updateResource } from "@/app/screens/resources/api";
import { newResourceID } from "@/app/screens/resources/ids";
import { type Kind, kindTitle, resourceTitle, useKinds } from "@/app/screens/resources/kinds";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader } from "@/design/components/ui/card";
import {
  Alert,
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Input, Textarea } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { ErrorState } from "@/design/components/ui/states";
import { ApiError, type Problem } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import {
  ownerScope,
  paths,
  type Recipient,
  type Step,
  type StepType,
  type Trigger,
  type TriggerType,
  useChannels,
  usePeople,
  usePersonName,
  useWorkflow,
  type Workflow,
  type WorkflowInput,
  type WorkflowSpec,
} from "../api";
import {
  blankSpec,
  cleanSpec,
  jsonOf,
  laterSteps,
  linesOf,
  mapOf,
  move,
  newStep,
  newTrigger,
  objectOf,
  problemPlace,
  type RecipientType,
  recipient,
  recipientType,
  recipientTypes,
  recipientValue,
  retype,
  stepTypes,
  triggerTypes,
  wordsOf,
} from "../model";
import {
  BackLink,
  Gate,
  m,
  OwnerField,
  SwitchRow,
  useChange,
  useDefaultOwner,
  withScreenMessages,
} from "../parts";

/** Marks a field as holding something the form can't send, or clears it. */
type Report = (field: string, problem: string | null) => void;

/** Text that must be a JSON object, kept as typed until it is one. */
function JsonField({
  field,
  label,
  description,
  value,
  onChange,
  report,
}: {
  field: string;
  label: string;
  description?: string;
  value: Record<string, unknown> | undefined;
  onChange: (value: Record<string, unknown>) => void;
  report: Report;
}) {
  const intl = useIntl();
  const [text, setText] = useState(() => jsonOf(value));
  const [bad, setBad] = useState(false);
  return (
    <Field
      label={label}
      {...(description ? { description } : {})}
      {...(bad ? { error: intl.formatMessage(m("automations.editor.badJson")) } : {})}
    >
      <Textarea
        className="font-mono text-xs"
        rows={4}
        spellCheck={false}
        value={text}
        onChange={(e) => {
          setText(e.target.value);
          const parsed = objectOf(e.target.value);
          setBad(parsed === undefined);
          report(field, parsed === undefined ? "json" : null);
          if (parsed !== undefined) {
            onChange(parsed);
          }
        }}
      />
    </Field>
  );
}

/** "name = value" lines that make a map, kept as typed until they do. */
function LinesField({
  field,
  label,
  description,
  value,
  onChange,
  report,
}: {
  field: string;
  label: string;
  description?: string;
  value: Record<string, string> | undefined;
  onChange: (value: Record<string, string>) => void;
  report: Report;
}) {
  const intl = useIntl();
  const [text, setText] = useState(() => linesOf(value));
  const [bad, setBad] = useState(0);
  return (
    <Field
      label={label}
      {...(description ? { description } : {})}
      {...(bad
        ? { error: intl.formatMessage(m("automations.editor.badLine"), { line: bad }) }
        : {})}
    >
      <Textarea
        className="font-mono text-xs"
        rows={3}
        spellCheck={false}
        value={text}
        onChange={(e) => {
          setText(e.target.value);
          const parsed = mapOf(e.target.value);
          const line = "line" in parsed ? parsed.line : 0;
          setBad(line);
          report(field, line ? "line" : null);
          if ("map" in parsed) {
            onChange(parsed.map);
          }
        }}
      />
    </Field>
  );
}

/** A choice among a few words, each with its own message. */
function Choice<T extends string>({
  label,
  value,
  options,
  text,
  onChange,
}: {
  label: string;
  value: T;
  options: readonly T[];
  text: (option: T) => string;
  onChange: (value: T) => void;
}) {
  return (
    <Field label={label}>
      <Select value={value} onValueChange={(v) => onChange(v as T)}>
        <SelectTrigger>
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          {options.map((o) => (
            <SelectItem key={o} value={o}>
              {text(o)}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </Field>
  );
}

/** A number field that keeps undefined for blank. */
function NumberField({
  label,
  description,
  value,
  onChange,
  min = 0,
  max,
}: {
  label: string;
  description?: string;
  value: number | undefined;
  onChange: (value: number | undefined) => void;
  min?: number;
  max?: number;
}) {
  return (
    <Field label={label} {...(description ? { description } : {})}>
      <Input
        type="number"
        min={min}
        {...(max !== undefined ? { max } : {})}
        value={value ?? ""}
        onChange={(e) => onChange(e.target.value === "" ? undefined : Number(e.target.value))}
      />
    </Field>
  );
}

/**
 * The kinds steps can act on, offered while someone types one, named in
 * the person's language once every module's words have loaded.
 */
function KindList({ id, kinds }: { id: string; kinds: readonly Kind[] }) {
  const intl = useIntl();
  const named = useRestsReady(useActiveModules());
  return (
    <datalist id={id}>
      {kinds.map((k) => (
        <option key={k.name} value={k.name}>
          {named ? kindTitle(intl, k) : null}
        </option>
      ))}
    </datalist>
  );
}

/** The recipients the workflow's scope allows, which the form sets. */
const AllowedRecipients = createContext<readonly RecipientType[]>(recipientTypes("server"));

/**
 * A choice among the users the person may see, by name, with whoever is
 * chosen already kept as a choice; with no users to choose from, as when
 * the person may not list them, their ID is typed instead.
 */
function PersonSelect({
  value,
  label,
  placeholder,
  taken = [],
  onChange,
}: {
  value: string;
  label: string;
  placeholder: string;
  /** People chosen elsewhere in the same list, who aren't offered again. */
  taken?: readonly string[];
  onChange: (person: string) => void;
}) {
  const { kind, people, pending, error } = usePeople();
  const known = people.some((u) => u.id === value);
  const name = usePersonName(value && !known ? value : undefined);
  if (!kind || error || (!pending && people.length === 0)) {
    return (
      <Input
        className="min-w-48 flex-1 font-mono"
        value={value}
        aria-label={label}
        placeholder={placeholder}
        spellCheck={false}
        onChange={(e) => onChange(e.target.value.trim())}
      />
    );
  }
  const choices = new Map<string, string>();
  for (const u of people) {
    if (u.id === value || !taken.includes(u.id)) {
      choices.set(u.id, resourceTitle(kind, u) || u.id);
    }
  }
  if (value && !choices.has(value)) {
    choices.set(value, name ?? value);
  }
  return (
    <Select value={value} onValueChange={onChange}>
      <SelectTrigger className="min-w-48 flex-1" aria-label={label}>
        <SelectValue placeholder={placeholder} />
      </SelectTrigger>
      <SelectContent>
        {[...choices]
          .sort((a, b) => a[1].localeCompare(b[1]))
          .map(([id, title]) => (
            <SelectItem key={id} value={id}>
              {title}
            </SelectItem>
          ))}
      </SelectContent>
    </Select>
  );
}

/**
 * A choice among the server's notification channels, by name; with none
 * to choose from, the channel's ID is typed instead.
 */
function ChannelSelect({
  value,
  label,
  onChange,
}: {
  value: string;
  label: string;
  onChange: (channel: string) => void;
}) {
  const intl = useIntl();
  const { kind, channels, pending, error } = useChannels(true);
  const placeholder = intl.formatMessage(m("automations.recipient.pickChannel"));
  if (!kind || error || (!pending && channels.length === 0)) {
    return (
      <Input
        className="min-w-48 flex-1 font-mono"
        value={value}
        aria-label={label}
        placeholder={intl.formatMessage(m("automations.recipient.placeholder"), {
          type: "channel",
        })}
        spellCheck={false}
        onChange={(e) => onChange(e.target.value.trim())}
      />
    );
  }
  const choices = new Map(channels.map((c) => [c.id, resourceTitle(kind, c) || c.id]));
  if (value && !choices.has(value)) {
    choices.set(value, value);
  }
  return (
    <Select value={value} onValueChange={onChange}>
      <SelectTrigger className="min-w-48 flex-1" aria-label={label}>
        <SelectValue placeholder={placeholder} />
      </SelectTrigger>
      <SelectContent>
        {[...choices]
          .sort((a, b) => a[1].localeCompare(b[1]))
          .map(([id, title]) => (
            <SelectItem key={id} value={id}>
              {title}
            </SelectItem>
          ))}
      </SelectContent>
    </Select>
  );
}

/**
 * Who may decide an approval, chosen one by one, anyone allowed to approve
 * deciding when nobody is; with no users to choose from, their IDs are
 * typed instead, kept as typed until they are words.
 */
function ApproversField({
  label,
  description,
  typedDescription,
  value,
  onChange,
}: {
  label: string;
  description: string;
  /** What the field says when IDs are typed. */
  typedDescription: string;
  value: string[];
  onChange: (value: string[]) => void;
}) {
  const intl = useIntl();
  const { kind, people, pending, error } = usePeople();
  const [text, setText] = useState(() => value.join(" "));
  if (!kind || error || (!pending && people.length === 0)) {
    return (
      <Field label={label} description={typedDescription}>
        <Input
          className="font-mono"
          value={text}
          spellCheck={false}
          onChange={(e) => {
            setText(e.target.value);
            onChange(wordsOf(e.target.value));
          }}
        />
      </Field>
    );
  }
  const add = intl.formatMessage(m("automations.approval.addApprover"));
  return (
    <fieldset className="flex flex-col gap-2">
      <legend className="font-medium text-sm">{label}</legend>
      <p className="text-muted-foreground text-sm">{description}</p>
      {value.map((person, i) => (
        // Approvers have no ID of their own; their place in the list is what the form edits.
        // biome-ignore lint/suspicious/noArrayIndexKey: rows are edited in place
        <div key={i} className="flex flex-wrap items-center gap-2">
          <PersonSelect
            value={person}
            label={intl.formatMessage(m("automations.approval.approver"), { number: i + 1 })}
            placeholder={add}
            taken={value}
            onChange={(next) => onChange(value.map((x, j) => (j === i ? next : x)))}
          />
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label={intl.formatMessage(m("automations.approval.removeApprover"), {
              number: i + 1,
            })}
            onClick={() => onChange(value.filter((_, j) => j !== i))}
          >
            <Trash2 aria-hidden="true" />
          </Button>
        </div>
      ))}
      <div className="flex flex-wrap items-center gap-2">
        <PersonSelect
          value=""
          label={add}
          placeholder={add}
          taken={value}
          onChange={(person) => {
            if (person !== "" && !value.includes(person)) {
              onChange([...value, person]);
            }
          }}
        />
      </div>
    </fieldset>
  );
}

/** Who a notification goes to: people, email addresses or channels. */
function RecipientsField({
  label,
  description,
  value,
  onChange,
}: {
  label: string;
  description?: string;
  value: Recipient[];
  onChange: (value: Recipient[]) => void;
}) {
  const intl = useIntl();
  const allowed = useContext(AllowedRecipients);
  const setValue = (i: number, text: string) =>
    onChange(value.map((x, j) => (j === i ? recipient(recipientType(x), text) : x)));
  const who = intl.formatMessage(m("automations.recipient.value"));
  return (
    <fieldset className="flex flex-col gap-2">
      <legend className="font-medium text-sm">{label}</legend>
      {description ? <p className="text-muted-foreground text-sm">{description}</p> : null}
      {value.map((r, i) => (
        // Recipients have no ID; their place in the list is what the form edits.
        // biome-ignore lint/suspicious/noArrayIndexKey: rows are edited in place
        <div key={i} className="flex flex-wrap items-center gap-2">
          <Select
            value={recipientType(r)}
            onValueChange={(t) =>
              onChange(
                value.map((x, j) =>
                  j === i ? recipient(t as RecipientType, recipientValue(x)) : x,
                ),
              )
            }
          >
            <SelectTrigger
              className="w-36"
              aria-label={intl.formatMessage(m("automations.recipient.type"))}
            >
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              {/* One the scope doesn't allow stays listed, for saving refuses it with why. */}
              {(allowed.includes(recipientType(r)) ? allowed : [...allowed, recipientType(r)]).map(
                (t) => (
                  <SelectItem key={t} value={t}>
                    {intl.formatMessage(m("automations.recipient.typeName"), { type: t })}
                  </SelectItem>
                ),
              )}
            </SelectContent>
          </Select>
          {recipientType(r) === "person" ? (
            <PersonSelect
              value={recipientValue(r)}
              label={who}
              placeholder={intl.formatMessage(m("automations.recipient.pickPerson"))}
              onChange={(person) => setValue(i, person)}
            />
          ) : recipientType(r) === "channel" ? (
            <ChannelSelect
              value={recipientValue(r)}
              label={who}
              onChange={(channel) => setValue(i, channel)}
            />
          ) : (
            <Input
              className="min-w-48 flex-1"
              type="email"
              value={recipientValue(r)}
              aria-label={who}
              placeholder={intl.formatMessage(m("automations.recipient.placeholder"), {
                type: "email",
              })}
              onChange={(e) => setValue(i, e.target.value)}
            />
          )}
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label={intl.formatMessage(m("automations.recipient.remove"))}
            onClick={() => onChange(value.filter((_, j) => j !== i))}
          >
            <Trash2 aria-hidden="true" />
          </Button>
        </div>
      ))}
      <div>
        <Button
          variant="outline"
          size="sm"
          onClick={() => onChange([...value, recipient(allowed[0] ?? "person", "")])}
        >
          <Plus aria-hidden="true" />
          {intl.formatMessage(m("automations.recipient.add"))}
        </Button>
      </div>
    </fieldset>
  );
}

/** The fields of a step's own type. */
function StepFields({
  step,
  steps,
  index,
  kinds,
  onChange,
  report,
}: {
  step: Step;
  steps: readonly Step[];
  index: number;
  kinds: readonly Kind[];
  onChange: (step: Step) => void;
  report: Report;
}) {
  const intl = useIntl();
  const listId = useId();
  const t = (id: Parameters<typeof m>[0], values?: Record<string, string | number>) =>
    intl.formatMessage(m(id), values);
  const field = (name: string) => `${step.id}.${name}`;
  switch (step.type) {
    case "action": {
      const a = step.action ?? { kind: "", op: "action" as const };
      const set = (patch: Partial<typeof a>) => onChange({ ...step, action: { ...a, ...patch } });
      const kind = kinds.find((k) => k.name === a.kind);
      const actions = kind?.actions?.map((x) => x.name) ?? [];
      // The action list shows the kind's first action until one is chosen,
      // so the step takes it too.
      const firstAction = (kindName: string, op: string, current: string | undefined) => {
        const names = kinds.find((k) => k.name === kindName)?.actions?.map((x) => x.name) ?? [];
        return op === "action" && names[0] && !(current && names.includes(current))
          ? { name: names[0] }
          : {};
      };
      return (
        <div className="grid gap-4 sm:grid-cols-2">
          <Field
            label={t("automations.action.kind")}
            description={t("automations.action.kindHelp")}
          >
            <Input
              list={listId}
              value={a.kind}
              onChange={(e) => {
                const next = e.target.value.trim();
                set({ kind: next, ...firstAction(next, a.op, a.name) });
              }}
            />
          </Field>
          <KindList id={listId} kinds={kinds} />
          <Choice
            label={t("automations.action.op")}
            value={a.op}
            options={["action", "create", "update", "delete"] as const}
            text={(op) => t("automations.action.opName", { op })}
            onChange={(op) => set({ op, ...firstAction(a.kind, op, a.name) })}
          />
          {a.op !== "create" ? (
            <Field
              label={t("automations.action.resource")}
              description={t("automations.action.resourceHelp")}
            >
              <Input
                className="font-mono"
                value={a.resource ?? ""}
                onChange={(e) => set({ resource: e.target.value })}
              />
            </Field>
          ) : (
            <Field
              label={t("automations.action.scope")}
              description={t("automations.action.scopeHelp")}
            >
              <Input
                className="font-mono"
                value={a.scope ?? ""}
                onChange={(e) => set({ scope: e.target.value })}
              />
            </Field>
          )}
          {a.op === "action" ? (
            actions.length > 0 ? (
              <Choice
                label={t("automations.action.name")}
                value={a.name && actions.includes(a.name) ? a.name : (actions[0] ?? "")}
                options={actions}
                text={(name) => name}
                onChange={(name) => set({ name })}
              />
            ) : (
              <Field label={t("automations.action.name")}>
                <Input
                  value={a.name ?? ""}
                  onChange={(e) => set({ name: e.target.value.trim() })}
                />
              </Field>
            )
          ) : null}
          {a.op === "action" ? (
            <div className="sm:col-span-2">
              <JsonField
                field={field("input")}
                label={t("automations.action.input")}
                description={t("automations.action.inputHelp")}
                value={a.input}
                onChange={(input) => set({ input })}
                report={report}
              />
            </div>
          ) : null}
          {a.op === "create" || a.op === "update" ? (
            <div className="sm:col-span-2">
              <JsonField
                field={field("spec")}
                label={t("automations.action.spec")}
                description={t(
                  a.op === "update"
                    ? "automations.action.patchHelp"
                    : "automations.action.specHelp",
                )}
                value={a.spec}
                onChange={(spec) => set({ spec })}
                report={report}
              />
            </div>
          ) : null}
        </div>
      );
    }
    case "read": {
      const r = step.read ?? { kind: "" };
      const set = (patch: Partial<typeof r>) => onChange({ ...step, read: { ...r, ...patch } });
      return (
        <div className="grid gap-4 sm:grid-cols-2">
          <Field label={t("automations.action.kind")}>
            <Input
              list={listId}
              value={r.kind}
              onChange={(e) => set({ kind: e.target.value.trim() })}
            />
          </Field>
          <KindList id={listId} kinds={kinds} />
          <Field
            label={t("automations.read.resource")}
            description={t("automations.read.resourceHelp")}
          >
            <Input
              className="font-mono"
              value={r.resource ?? ""}
              onChange={(e) => set({ resource: e.target.value })}
            />
          </Field>
          <LinesField
            field={field("labels")}
            label={t("automations.read.labels")}
            description={t("automations.read.labelsHelp")}
            value={r.labels}
            onChange={(labels) => set({ labels })}
            report={report}
          />
          <NumberField
            label={t("automations.read.limit")}
            value={r.limit}
            max={500}
            onChange={(limit) => set(limit === undefined ? { limit: 0 } : { limit })}
          />
        </div>
      );
    }
    case "condition": {
      const c = step.condition ?? { expression: "" };
      const set = (patch: Partial<typeof c>) =>
        onChange({ ...step, condition: { ...c, ...patch } });
      const later = laterSteps(steps, index);
      const none = "__next";
      return (
        <div className="grid gap-4 sm:grid-cols-2">
          <div className="sm:col-span-2">
            <Field
              label={t("automations.condition.expression")}
              description={t("automations.condition.expressionHelp")}
            >
              <Input
                className="font-mono"
                value={c.expression}
                onChange={(e) => set({ expression: e.target.value })}
              />
            </Field>
          </div>
          <Choice
            label={t("automations.condition.else")}
            value={c.else ?? "stop"}
            options={["stop", "fail", "continue"] as const}
            text={(v) => t("automations.condition.elseName", { else: v })}
            onChange={(v) => set({ else: v })}
          />
          <Choice
            label={t("automations.condition.goto")}
            value={c.goto && later.includes(c.goto) ? c.goto : none}
            options={[none, ...later]}
            text={(v) => (v === none ? t("automations.condition.next") : v)}
            onChange={(v) => {
              const { goto: _goto, ...rest } = c;
              onChange({ ...step, condition: v === none ? rest : { ...rest, goto: v } });
            }}
          />
          <div className="sm:col-span-2">
            <Field label={t("automations.condition.message")}>
              <Input value={c.message ?? ""} onChange={(e) => set({ message: e.target.value })} />
            </Field>
          </div>
        </div>
      );
    }
    case "wait": {
      const w = step.wait ?? {};
      const mode: "duration" | "until" | "condition" = w.condition
        ? "condition"
        : w.until !== undefined && w.duration === undefined
          ? "until"
          : "duration";
      return (
        <div className="grid gap-4 sm:grid-cols-2">
          <Choice
            label={t("automations.wait.mode")}
            value={mode}
            options={["duration", "until", "condition"] as const}
            text={(v) => t("automations.wait.modeName", { mode: v })}
            onChange={(v) =>
              onChange({
                ...step,
                wait:
                  v === "duration"
                    ? { duration: "5m" }
                    : v === "until"
                      ? { until: "" }
                      : { condition: "true", duration: "1h", pollSeconds: 60 },
              })
            }
          />
          {mode === "until" ? (
            <Field
              label={t("automations.wait.until")}
              description={t("automations.wait.untilHelp")}
            >
              <Input
                className="font-mono"
                value={w.until ?? ""}
                onChange={(e) => onChange({ ...step, wait: { ...w, until: e.target.value } })}
              />
            </Field>
          ) : (
            <Field
              label={t(
                mode === "condition" ? "automations.wait.atMost" : "automations.wait.duration",
              )}
              description={t("automations.wait.durationHelp")}
            >
              <Input
                className="font-mono"
                value={w.duration ?? ""}
                onChange={(e) =>
                  onChange({ ...step, wait: { ...w, duration: e.target.value.trim() } })
                }
              />
            </Field>
          )}
          {mode === "condition" ? (
            <>
              <Field
                label={t("automations.wait.condition")}
                description={t("automations.wait.conditionHelp")}
              >
                <Input
                  className="font-mono"
                  value={w.condition ?? ""}
                  onChange={(e) => onChange({ ...step, wait: { ...w, condition: e.target.value } })}
                />
              </Field>
              <NumberField
                label={t("automations.wait.poll")}
                value={w.pollSeconds}
                max={86400}
                onChange={(pollSeconds) =>
                  onChange({
                    ...step,
                    wait: { ...w, ...(pollSeconds ? { pollSeconds } : { pollSeconds: 0 }) },
                  })
                }
              />
            </>
          ) : null}
        </div>
      );
    }
    case "approval": {
      const a = step.approval ?? {};
      const set = (patch: Partial<typeof a>) => onChange({ ...step, approval: { ...a, ...patch } });
      return (
        <div className="grid gap-4 sm:grid-cols-2">
          <div className="sm:col-span-2">
            <Field
              label={t("automations.approval.message")}
              description={t("automations.approval.messageHelp")}
            >
              <Textarea
                rows={2}
                value={a.message ?? ""}
                onChange={(e) => set({ message: e.target.value })}
              />
            </Field>
          </div>
          <div className="sm:col-span-2">
            <ApproversField
              label={t("automations.approval.approvers")}
              description={t("automations.approval.approversHelp")}
              typedDescription={t("automations.approval.approversTyped")}
              value={a.approvers ?? []}
              onChange={(approvers) => set({ approvers })}
            />
          </div>
          <NumberField
            label={t("automations.approval.timeout")}
            value={a.timeoutMinutes}
            max={43200}
            onChange={(timeoutMinutes) => set({ timeoutMinutes: timeoutMinutes ?? 0 })}
          />
        </div>
      );
    }
    case "notify": {
      const n = step.notify ?? { title: "", to: [] };
      const set = (patch: Partial<typeof n>) => onChange({ ...step, notify: { ...n, ...patch } });
      return (
        <div className="grid gap-4 sm:grid-cols-2">
          <Field label={t("automations.notify.title")}>
            <Input value={n.title} onChange={(e) => set({ title: e.target.value })} />
          </Field>
          <Choice
            label={t("automations.notify.severity")}
            value={n.severity ?? "info"}
            options={["info", "notice", "warning", "error", "critical"] as const}
            text={(v) => t("automations.severity", { severity: v })}
            onChange={(severity) => set({ severity })}
          />
          <div className="sm:col-span-2">
            <Field
              label={t("automations.notify.body")}
              description={t("automations.notify.bodyHelp")}
            >
              <Textarea
                rows={3}
                value={n.body ?? ""}
                onChange={(e) => set({ body: e.target.value })}
              />
            </Field>
          </div>
          <div className="sm:col-span-2">
            <RecipientsField
              label={t("automations.notify.to")}
              value={n.to ?? []}
              onChange={(to) => set({ to })}
            />
          </div>
        </div>
      );
    }
    case "recipe": {
      const r = step.recipe ?? { item: "" };
      const set = (patch: Partial<typeof r>) => onChange({ ...step, recipe: { ...r, ...patch } });
      return (
        <div className="grid gap-4 sm:grid-cols-3">
          <Field label={t("automations.recipe.catalog")}>
            <Input
              value={r.catalog ?? ""}
              onChange={(e) => set({ catalog: e.target.value.trim() })}
            />
          </Field>
          <Field
            label={t("automations.recipe.module")}
            description={t("automations.recipe.moduleHelp")}
          >
            <Input
              value={r.module ?? ""}
              onChange={(e) => set({ module: e.target.value.trim() })}
            />
          </Field>
          <Field label={t("automations.recipe.item")}>
            <Input value={r.item} onChange={(e) => set({ item: e.target.value.trim() })} />
          </Field>
          <div className="sm:col-span-3">
            <JsonField
              field={field("recipe")}
              label={t("automations.recipe.inputs")}
              description={t("automations.recipe.inputsHelp")}
              value={r.inputs}
              onChange={(inputs) => set({ inputs })}
              report={report}
            />
          </div>
        </div>
      );
    }
  }
}

/** One step in the editor: its type, ID and name, its own fields, and when and how it runs. */
function StepCard({
  step,
  steps,
  index,
  kinds,
  onChange,
  onMove,
  onRemove,
  report,
}: {
  step: Step;
  steps: readonly Step[];
  index: number;
  kinds: readonly Kind[];
  onChange: (step: Step) => void;
  onMove: (to: number) => void;
  onRemove: () => void;
  report: Report;
}) {
  const intl = useIntl();
  const t = (id: Parameters<typeof m>[0], values?: Record<string, string | number>) =>
    intl.formatMessage(m(id), values);
  const taken = steps.map((s) => s.id);
  const badId =
    !/^[a-zA-Z][a-zA-Z0-9_]*$/.test(step.id) || taken.filter((id) => id === step.id).length > 1;
  return (
    <Card>
      <CardHeader className="flex flex-row flex-wrap items-center justify-between gap-2">
        <span className="font-medium text-sm">
          {t("automations.editor.stepNumber", { number: index + 1 })}
        </span>
        <span className="flex gap-1">
          <Button
            variant="ghost"
            size="icon-sm"
            disabled={index === 0}
            aria-label={t("automations.editor.moveUp")}
            onClick={() => onMove(index - 1)}
          >
            <ArrowUp aria-hidden="true" />
          </Button>
          <Button
            variant="ghost"
            size="icon-sm"
            disabled={index === steps.length - 1}
            aria-label={t("automations.editor.moveDown")}
            onClick={() => onMove(index + 1)}
          >
            <ArrowDown aria-hidden="true" />
          </Button>
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label={t("automations.editor.removeStep")}
            onClick={onRemove}
          >
            <Trash2 aria-hidden="true" />
          </Button>
        </span>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <div className="grid gap-4 sm:grid-cols-3">
          <Choice
            label={t("automations.editor.stepType")}
            value={step.type}
            options={stepTypes}
            text={(type) => t("automations.step.typeName", { type })}
            onChange={(type: StepType) => onChange(retype(step, type, taken))}
          />
          <Field
            label={t("automations.editor.stepId")}
            description={t("automations.editor.stepIdHelp")}
            {...(badId ? { error: t("automations.editor.badStepId") } : {})}
          >
            <Input
              className="font-mono"
              value={step.id}
              onChange={(e) => onChange({ ...step, id: e.target.value.trim() })}
            />
          </Field>
          <Field label={t("automations.editor.stepName")}>
            <Input
              value={step.name ?? ""}
              onChange={(e) => onChange({ ...step, name: e.target.value })}
            />
          </Field>
        </div>
        <StepFields
          step={step}
          steps={steps}
          index={index}
          kinds={kinds}
          onChange={onChange}
          report={report}
        />
        <Collapsible>
          <CollapsibleTrigger className="text-muted-foreground text-sm">
            {t("automations.editor.advanced")}
          </CollapsibleTrigger>
          <CollapsibleContent className="grid gap-4 pt-3 sm:grid-cols-2">
            <div className="sm:col-span-2">
              <Field
                label={t("automations.editor.if")}
                description={t("automations.editor.ifHelp")}
              >
                <Input
                  className="font-mono"
                  value={step.if ?? ""}
                  onChange={(e) => onChange({ ...step, if: e.target.value })}
                />
              </Field>
            </div>
            <div className="sm:col-span-2">
              <LinesField
                field={`${step.id}.set`}
                label={t("automations.editor.set")}
                description={t("automations.editor.setHelp")}
                value={step.set}
                onChange={(set) => onChange({ ...step, set })}
                report={report}
              />
            </div>
            <NumberField
              label={t("automations.editor.attempts")}
              description={t("automations.editor.attemptsHelp")}
              value={step.retry?.attempts}
              min={1}
              max={10}
              onChange={(attempts) =>
                onChange({ ...step, retry: { ...(step.retry ?? {}), attempts: attempts ?? 1 } })
              }
            />
            <NumberField
              label={t("automations.editor.delay")}
              value={step.retry?.delaySeconds}
              max={86400}
              onChange={(delaySeconds) =>
                onChange({
                  ...step,
                  retry: {
                    attempts: step.retry?.attempts ?? 1,
                    ...(step.retry ?? {}),
                    delaySeconds: delaySeconds ?? 0,
                  },
                })
              }
            />
            <NumberField
              label={t("automations.editor.stepTimeout")}
              value={step.timeoutSeconds}
              max={2592000}
              onChange={(timeoutSeconds) =>
                onChange({ ...step, timeoutSeconds: timeoutSeconds ?? 0 })
              }
            />
            <SwitchRow
              className="self-end"
              checked={Boolean(step.continueOnError)}
              onCheckedChange={(v) => onChange({ ...step, continueOnError: v })}
              label={t("automations.editor.continueOnError")}
            />
          </CollapsibleContent>
        </Collapsible>
      </CardContent>
    </Card>
  );
}

/** A trigger in the editor. */
function TriggerRow({
  trigger,
  taken,
  onChange,
  onRemove,
}: {
  trigger: Trigger;
  taken: readonly string[];
  onChange: (trigger: Trigger) => void;
  onRemove: () => void;
}) {
  const intl = useIntl();
  const t = (id: Parameters<typeof m>[0], values?: Record<string, string | number>) =>
    intl.formatMessage(m(id), values);
  const badId =
    !/^[a-z0-9][a-z0-9-]*$/.test(trigger.id) || taken.filter((id) => id === trigger.id).length > 1;
  return (
    <li className="flex flex-col gap-4 rounded-lg border border-border bg-card p-4">
      <div className="grid gap-4 sm:grid-cols-[1fr_1fr_auto]">
        <Choice
          label={t("automations.editor.triggerType")}
          value={trigger.type}
          options={triggerTypes}
          text={(type) => t("automations.trigger.type", { type })}
          onChange={(type: TriggerType) => onChange({ ...newTrigger(type, []), id: trigger.id })}
        />
        <Field
          label={t("automations.editor.triggerId")}
          {...(badId ? { error: t("automations.editor.badTriggerId") } : {})}
        >
          <Input
            className="font-mono"
            value={trigger.id}
            onChange={(e) => onChange({ ...trigger, id: e.target.value.trim() })}
          />
        </Field>
        <Button
          variant="ghost"
          size="icon-sm"
          className="self-end"
          aria-label={t("automations.editor.removeTrigger")}
          onClick={onRemove}
        >
          <Trash2 aria-hidden="true" />
        </Button>
      </div>
      {trigger.type === "schedule" ? (
        <div className="grid gap-4 sm:grid-cols-2">
          <Field
            label={t("automations.editor.schedule")}
            description={t("automations.editor.scheduleHelp")}
          >
            <Input
              className="font-mono"
              value={trigger.schedule ?? ""}
              onChange={(e) => onChange({ ...trigger, schedule: e.target.value })}
            />
          </Field>
          <Field
            label={t("automations.editor.timezone")}
            description={t("automations.editor.timezoneHelp")}
          >
            <Input
              value={trigger.timezone ?? ""}
              onChange={(e) => onChange({ ...trigger, timezone: e.target.value.trim() })}
            />
          </Field>
        </div>
      ) : null}
      {trigger.type === "event" ? (
        <div className="grid gap-4 sm:grid-cols-2">
          <Field
            label={t("automations.editor.events")}
            description={t("automations.editor.eventsHelp")}
          >
            <Input
              className="font-mono"
              value={(trigger.events ?? []).join(" ")}
              onChange={(e) => onChange({ ...trigger, events: wordsOf(e.target.value) })}
            />
          </Field>
          <Choice
            label={t("automations.editor.minSeverity")}
            value={trigger.minSeverity ?? "info"}
            options={["info", "notice", "warning", "error", "critical"] as const}
            text={(v) => t("automations.severity", { severity: v })}
            onChange={(minSeverity) => onChange({ ...trigger, minSeverity })}
          />
          <div className="sm:col-span-2">
            <Field
              label={t("automations.editor.filter")}
              description={t("automations.editor.filterHelp")}
            >
              <Input
                className="font-mono"
                value={trigger.filter ?? ""}
                onChange={(e) => onChange({ ...trigger, filter: e.target.value })}
              />
            </Field>
          </div>
        </div>
      ) : null}
      {trigger.type === "webhook" ? (
        <p className="text-muted-foreground text-sm">{t("automations.editor.webhookHelp")}</p>
      ) : null}
    </li>
  );
}

/** An input a run asks for, in the editor. */
function InputRow({
  input,
  onChange,
  onRemove,
}: {
  input: WorkflowInput;
  onChange: (input: WorkflowInput) => void;
  onRemove: () => void;
}) {
  const intl = useIntl();
  const t = (id: Parameters<typeof m>[0], values?: Record<string, string | number>) =>
    intl.formatMessage(m(id), values);
  return (
    <li className="grid gap-3 rounded-lg border border-border bg-card p-4 sm:grid-cols-[1fr_1fr_10rem_auto]">
      <Field label={t("automations.input.name")}>
        <Input
          className="font-mono"
          value={input.name}
          onChange={(e) => onChange({ ...input, name: e.target.value.trim() })}
        />
      </Field>
      <Field label={t("automations.input.title")}>
        <Input
          value={input.title ?? ""}
          onChange={(e) => onChange({ ...input, title: e.target.value })}
        />
      </Field>
      <Choice
        label={t("automations.input.type")}
        value={input.type ?? "string"}
        options={["string", "number", "boolean", "resource"] as const}
        text={(type) => t("automations.input.typeName", { type })}
        onChange={(type) => onChange({ ...input, type })}
      />
      <Button
        variant="ghost"
        size="icon-sm"
        className="self-end"
        aria-label={t("automations.input.remove")}
        onClick={onRemove}
      >
        <Trash2 aria-hidden="true" />
      </Button>
      {input.type === "resource" ? (
        <Field label={t("automations.action.kind")}>
          <Input
            value={input.kind ?? ""}
            onChange={(e) => onChange({ ...input, kind: e.target.value.trim() })}
          />
        </Field>
      ) : null}
      <SwitchRow
        className="self-end"
        checked={Boolean(input.required)}
        onCheckedChange={(v) => onChange({ ...input, required: v })}
        label={t("automations.input.required")}
      />
    </li>
  );
}

/**
 * Who is responsible for the workflow's runs, whom the audit log names
 * beside it: whoever saves a new workflow unless they choose someone, and
 * the person named before otherwise. The panel lets someone name only
 * themselves or people they may manage who may see the workflow.
 */
function ResponsibleField({
  value,
  named,
  existing,
  onChange,
}: {
  value: string;
  /** Who the workflow named when the editor opened, kept as a choice. */
  named: string;
  /** Whether the workflow is saved already, so naming nobody stays nobody. */
  existing: boolean;
  onChange: (person: string) => void;
}) {
  const intl = useIntl();
  const { session } = useSession();
  const { kind, people, error, refetch } = usePeople();
  const me = session?.user.id ?? "";
  const myName = session?.user.username || session?.user.name || "";
  const namedName = usePersonName(named && named !== me ? named : undefined);
  const choices = new Map<string, string>();
  for (const u of people) {
    if (u.id !== me) {
      choices.set(u.id, resourceTitle(kind, u));
    }
  }
  if (named && named !== me && !choices.has(named)) {
    choices.set(named, namedName ?? named);
  }
  if (value && value !== me && !choices.has(value)) {
    choices.set(value, value);
  }
  // A new workflow names whoever saves it, so "you" stands for nobody named
  // yet; one saved without anyone named keeps nobody until someone is chosen.
  const shown = value === "" ? (existing ? "none" : "me") : value === me ? "me" : value;
  return (
    <div className="sm:col-span-2">
      <Field
        label={intl.formatMessage(m("automations.editor.responsible"))}
        description={intl.formatMessage(m("automations.editor.responsibleHelp"))}
      >
        <Select
          value={shown}
          onValueChange={(v) => onChange(v === "me" ? me : v === "none" ? "" : v)}
        >
          <SelectTrigger className="max-w-md">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {shown === "none" ? (
              <SelectItem value="none">
                {intl.formatMessage(m("automations.editor.responsibleNobody"))}
              </SelectItem>
            ) : null}
            <SelectItem value="me">
              {myName
                ? intl.formatMessage(m("automations.editor.responsibleMe"), { name: myName })
                : intl.formatMessage(m("automations.editor.responsibleYou"))}
            </SelectItem>
            {[...choices]
              .sort((a, b) => a[1].localeCompare(b[1]))
              .map(([id, name]) => (
                <SelectItem key={id} value={id}>
                  {name}
                </SelectItem>
              ))}
          </SelectContent>
        </Select>
      </Field>
      {error ? (
        <ErrorState
          className="mt-3"
          title={intl.formatMessage(m("automations.editor.peopleFailed"))}
          error={error}
          onRetry={refetch}
        />
      ) : null}
    </div>
  );
}

/** A group of the editor's fields, under its heading. */
function Part({
  title,
  description,
  children,
}: {
  title: string;
  description?: string;
  children: ReactNode;
}) {
  return (
    <section className="flex flex-col gap-3">
      <div className="flex flex-col gap-0.5">
        <h2 className="font-semibold text-base">{title}</h2>
        {description ? <p className="text-muted-foreground text-sm">{description}</p> : null}
      </div>
      {children}
    </section>
  );
}

type FieldProblem = NonNullable<Problem["errors"]>[number];

const placeWords = {
  step: "automations.editor.problemStep",
  trigger: "automations.editor.problemTrigger",
  input: "automations.editor.problemInput",
} as const;

/** The step editor's form, for a new workflow or one that exists. */
function Form({ kind, workflow }: { kind: Kind; workflow?: Workflow }) {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const kinds = useKinds();
  const fallback = useDefaultOwner(workflow === undefined);
  const t = (id: Parameters<typeof m>[0], values?: Record<string, string | number>) =>
    intl.formatMessage(m(id), values);
  const [id] = useState(() => workflow?.id ?? newResourceID(kind.prefix));
  const [spec, setSpec] = useState<WorkflowSpec>(() => workflow?.spec ?? blankSpec());
  const [owner, setOwner] = useState<string | null>(null);
  const [problems, setProblems] = useState<Record<string, string>>({});
  const report = useCallback<Report>((field, problem) => {
    setProblems((p) => {
      if ((p[field] ?? null) === problem) {
        return p;
      }
      const next = { ...p };
      if (problem === null) {
        delete next[field];
      } else {
        next[field] = problem;
      }
      return next;
    });
  }, []);
  // The fields the last preview refused, shown by the button that sent it,
  // since the dialog only says that some were.
  const [refused, setRefused] = useState<FieldProblem[]>([]);
  const change = useChange({
    onApplied: () => void navigate({ to: paths.workflow(id) }),
    onRefused: (error) => setRefused(error instanceof ApiError ? (error.problem.errors ?? []) : []),
  });
  const steps = spec.steps ?? [];
  const triggers = spec.triggers ?? [];
  const inputs = spec.inputs ?? [];
  const set = (patch: Partial<WorkflowSpec>) => setSpec((s) => ({ ...s, ...patch }));
  const setSteps = (next: Step[]) => set({ steps: next });
  const place = owner ?? fallback.place;
  const allowed = recipientTypes(workflow ? workflow.scope?.level : ownerScope(place).level);
  const ready =
    spec.name.trim() !== "" &&
    steps.length > 0 &&
    Object.keys(problems).length === 0 &&
    (workflow !== undefined || place !== "");

  const save = () => {
    setRefused([]);
    const clean = cleanSpec(spec);
    if (workflow) {
      change.start(t("automations.editor.change", { name: clean.name }), undefined, {
        send: (options) =>
          updateResource(
            api,
            kind,
            workflow.id,
            { spec: clean, revision: workflow.revision },
            options,
          ),
      });
      return;
    }
    change.start(
      t("automations.editor.create", { name: clean.name }),
      t("automations.editor.createDescription"),
      {
        send: (options) =>
          createResource(api, kind, { id, spec: clean, scope: ownerScope(place) }, options),
      },
    );
  };

  return (
    <AllowedRecipients.Provider value={allowed}>
      <div className="mx-auto flex max-w-4xl flex-col gap-8">
        <header className="flex flex-col gap-3">
          <BackLink to={workflow ? paths.workflow(workflow.id) : paths.workflows}>
            {t(workflow ? "automations.editor.backToWorkflow" : "automations.back")}
          </BackLink>
          <div className="flex flex-col gap-1">
            <h1 className="font-semibold text-2xl">
              {workflow
                ? t("automations.editor.editTitle", { name: workflow.spec.name })
                : t("automations.editor.newTitle")}
            </h1>
            <p className="text-muted-foreground">{t("automations.editor.description")}</p>
          </div>
        </header>

        <Part title={t("automations.editor.about")}>
          <div className="grid gap-4 sm:grid-cols-2">
            <Field
              label={t("automations.editor.name")}
              required
              requiredLabel={t("automations.required")}
            >
              <Input
                value={spec.name}
                maxLength={100}
                placeholder={t("automations.editor.namePlaceholder")}
                onChange={(e) => set({ name: e.target.value })}
              />
            </Field>
            {workflow ? null : <OwnerField value={place} onChange={setOwner} />}
            <div className="sm:col-span-2">
              <Field label={t("automations.editor.descriptionField")}>
                <Textarea
                  rows={2}
                  value={spec.description ?? ""}
                  onChange={(e) => set({ description: e.target.value })}
                />
              </Field>
            </div>
          </div>
        </Part>

        <Part
          title={t("automations.editor.triggers")}
          description={t("automations.editor.triggersHelp")}
        >
          <ul className="flex flex-col gap-2">
            {triggers.map((tr, i) => (
              <TriggerRow
                // A trigger's ID is edited in this row, so its place is its key.
                // biome-ignore lint/suspicious/noArrayIndexKey: IDs change as they're typed
                key={i}
                trigger={tr}
                taken={triggers.map((x) => x.id)}
                onChange={(next) => set({ triggers: triggers.map((x, j) => (j === i ? next : x)) })}
                onRemove={() => set({ triggers: triggers.filter((_, j) => j !== i) })}
              />
            ))}
          </ul>
          <div className="flex flex-wrap gap-2">
            {triggerTypes.map((type) => (
              <Button
                key={type}
                variant="outline"
                size="sm"
                onClick={() =>
                  set({
                    triggers: [
                      ...triggers,
                      newTrigger(
                        type,
                        triggers.map((x) => x.id),
                      ),
                    ],
                  })
                }
              >
                <Plus aria-hidden="true" />
                {t("automations.trigger.type", { type })}
              </Button>
            ))}
          </div>
        </Part>

        <Part
          title={t("automations.editor.inputs")}
          description={t("automations.editor.inputsHelp")}
        >
          <ul className="flex flex-col gap-2">
            {inputs.map((input, i) => (
              <InputRow
                // biome-ignore lint/suspicious/noArrayIndexKey: names change as they're typed
                key={i}
                input={input}
                onChange={(next) => set({ inputs: inputs.map((x, j) => (j === i ? next : x)) })}
                onRemove={() => set({ inputs: inputs.filter((_, j) => j !== i) })}
              />
            ))}
          </ul>
          <div>
            <Button
              variant="outline"
              size="sm"
              onClick={() =>
                set({ inputs: [...inputs, { name: `input${inputs.length + 1}`, type: "string" }] })
              }
            >
              <Plus aria-hidden="true" />
              {t("automations.input.add")}
            </Button>
          </div>
          <LinesField
            field="variables"
            label={t("automations.editor.variables")}
            description={t("automations.editor.variablesHelp")}
            value={spec.variables}
            onChange={(variables) => set({ variables })}
            report={report}
          />
        </Part>

        <Part title={t("automations.editor.steps")} description={t("automations.editor.stepsHelp")}>
          <ol className="flex flex-col gap-3">
            {steps.map((step, i) => (
              <li
                // biome-ignore lint/suspicious/noArrayIndexKey: a step's ID is edited in its card
                key={i}
              >
                <StepCard
                  step={step}
                  steps={steps}
                  index={i}
                  kinds={kinds.data ?? []}
                  onChange={(next) => setSteps(steps.map((s, j) => (j === i ? next : s)))}
                  onMove={(to) => setSteps(move(steps, i, to))}
                  onRemove={() => setSteps(steps.filter((_, j) => j !== i))}
                  report={report}
                />
              </li>
            ))}
          </ol>
          <div className="flex flex-wrap gap-2">
            {stepTypes.map((type) => (
              <Button
                key={type}
                variant="outline"
                size="sm"
                onClick={() =>
                  setSteps([
                    ...steps,
                    newStep(
                      type,
                      steps.map((s) => s.id),
                    ),
                  ])
                }
              >
                <Plus aria-hidden="true" />
                {t("automations.step.typeName", { type })}
              </Button>
            ))}
          </div>
        </Part>

        <Part title={t("automations.editor.runs")} description={t("automations.editor.runsHelp")}>
          <div className="grid gap-4 sm:grid-cols-2">
            <ResponsibleField
              value={spec.identity?.owner ?? ""}
              named={workflow?.spec.identity?.owner ?? ""}
              existing={workflow !== undefined}
              onChange={(who) =>
                set({
                  identity: {
                    ...(spec.identity ?? {}),
                    ...(who ? { owner: who } : { owner: undefined }),
                  },
                })
              }
            />
            <div className="sm:col-span-2">
              <Field
                label={t("automations.editor.permissions")}
                description={t("automations.editor.permissionsHelp")}
              >
                <Input
                  className="font-mono"
                  value={(spec.identity?.permissions ?? []).join(" ")}
                  onChange={(e) =>
                    set({
                      identity: { ...(spec.identity ?? {}), permissions: wordsOf(e.target.value) },
                    })
                  }
                />
              </Field>
            </div>
            <NumberField
              label={t("automations.editor.limit")}
              description={t("automations.editor.limitHelp")}
              value={spec.concurrency?.limit}
              max={20}
              onChange={(limit) =>
                set({ concurrency: { ...(spec.concurrency ?? {}), limit: limit ?? 0 } })
              }
            />
            <Choice
              label={t("automations.editor.whenBusy")}
              value={spec.concurrency?.whenBusy ?? "queue"}
              options={["queue", "skip"] as const}
              text={(v) => t("automations.editor.whenBusyName", { busy: v })}
              onChange={(whenBusy) =>
                set({ concurrency: { ...(spec.concurrency ?? {}), whenBusy } })
              }
            />
            <NumberField
              label={t("automations.editor.timeout")}
              description={t("automations.editor.timeoutHelp")}
              value={spec.timeoutMinutes}
              max={43200}
              onChange={(timeoutMinutes) => set({ timeoutMinutes: timeoutMinutes ?? 0 })}
            />
            <div className="sm:col-span-2">
              <RecipientsField
                label={t("automations.editor.onFailure")}
                description={t("automations.editor.onFailureHelp")}
                value={spec.onFailure ?? []}
                onChange={(onFailure) => set({ onFailure })}
              />
            </div>
          </div>
        </Part>

        {refused.length > 0 ? (
          <Alert tone="danger" title={t("automations.editor.refused")}>
            <ul className="flex flex-col gap-1 text-sm">
              {refused.map((p) => {
                const place = problemPlace(p.location ?? "");
                return (
                  <li key={`${p.location}:${p.message}`}>
                    {place.part
                      ? `${t(placeWords[place.part], { number: place.number ?? 0 })}, `
                      : null}
                    {place.field ? (
                      <code translate="no" className="font-mono">
                        {place.field}
                      </code>
                    ) : null}
                    {place.field ? ": " : null}
                    {p.message}
                  </li>
                );
              })}
            </ul>
          </Alert>
        ) : null}
        <div className="flex flex-wrap items-center gap-3 border-border border-t pt-4">
          <Button onClick={save} disabled={!ready}>
            <Save aria-hidden="true" />
            {t(workflow ? "automations.editor.save" : "automations.editor.add")}
          </Button>
          {!ready ? (
            <span className="text-muted-foreground text-sm">
              {t("automations.editor.notReady")}
            </span>
          ) : null}
        </div>
        {change.dialog}
      </div>
    </AllowedRecipients.Provider>
  );
}

/** The step editor: a new workflow, or the steps of one that exists. */
function Editor() {
  const intl = useIntl();
  const { workflowId } = useParams({ strict: false }) as { workflowId?: string };
  const { kind, workflow, isPending, error, refetch } = useWorkflow(workflowId);
  const waiting = workflowId ? isPending : !kind;
  return (
    <Gate
      pending={waiting}
      error={workflowId ? error : null}
      failed={intl.formatMessage(m("automations.workflow.failed"))}
      onRetry={() => void refetch()}
    >
      {kind && (!workflowId || workflow) ? (
        <Form key={workflow?.id ?? "new"} kind={kind} {...(workflow ? { workflow } : {})} />
      ) : null}
    </Gate>
  );
}

export default withScreenMessages(Editor);
