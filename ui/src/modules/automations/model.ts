import type { Recipient, Step, StepType, Trigger, TriggerType, WorkflowSpec } from "./api";

/*
 * What the step editor does to a workflow's settings, apart from how it
 * shows them, so it can be tested on its own. The panel checks everything
 * again when the change is previewed; these only keep the form sensible.
 */

/** The kinds of step, in the order the editor offers them. */
export const stepTypes: readonly StepType[] = [
  "action",
  "read",
  "condition",
  "wait",
  "approval",
  "notify",
  "recipe",
];

/** The kinds of trigger, in the order the editor offers them. */
export const triggerTypes: readonly TriggerType[] = ["manual", "schedule", "event", "webhook"];

/** An ID made from a word that none of taken has, in the form IDs take. */
export function uniqueId(word: string, taken: readonly string[], separator = "_"): string {
  for (let n = 1; ; n++) {
    const id = n === 1 ? word : `${word}${separator}${n}`;
    if (!taken.includes(id)) {
      return id;
    }
  }
}

/** A new step of a type, with what that type needs to start from. */
export function newStep(type: StepType, taken: readonly string[]): Step {
  const id = uniqueId(type, taken);
  switch (type) {
    case "action":
      return { id, type, action: { kind: "", op: "action", name: "" } };
    case "read":
      return { id, type, read: { kind: "" } };
    case "condition":
      return { id, type, condition: { expression: "", else: "stop" } };
    case "wait":
      return { id, type, wait: { duration: "5m" } };
    case "approval":
      return { id, type, approval: { message: "", timeoutMinutes: 1440 } };
    case "notify":
      return { id, type, notify: { title: "", to: [] } };
    case "recipe":
      return { id, type, recipe: { catalog: "official", item: "" } };
  }
}

/** A step changed to another type, keeping its ID, name and when it runs. */
export function retype(step: Step, type: StepType, taken: readonly string[]): Step {
  const fresh = newStep(
    type,
    taken.filter((id) => id !== step.id),
  );
  return {
    ...fresh,
    id: step.id,
    ...(step.name ? { name: step.name } : {}),
    ...(step.if ? { if: step.if } : {}),
  };
}

/** A new trigger of a type. */
export function newTrigger(type: TriggerType, taken: readonly string[]): Trigger {
  const id = uniqueId(type, taken, "-");
  switch (type) {
    case "schedule":
      return { id, type, schedule: "0 6 * * *" };
    case "event":
      return { id, type, events: [] };
    default:
      return { id, type };
  }
}

/** The list with the item at from moved to to. */
export function move<T>(list: readonly T[], from: number, to: number): T[] {
  if (to < 0 || to >= list.length || from === to) {
    return [...list];
  }
  const next = [...list];
  const [item] = next.splice(from, 1);
  if (item !== undefined) {
    next.splice(to, 0, item);
  }
  return next;
}

/** "name = value" lines, one per entry, from a map. */
export function linesOf(map: Record<string, string> | undefined): string {
  return Object.entries(map ?? {})
    .map(([k, v]) => `${k} = ${v}`)
    .join("\n");
}

/**
 * A map from "name = value" lines, or the 1-based line that isn't one.
 * Blank lines are left out.
 */
export function mapOf(text: string): { map: Record<string, string> } | { line: number } {
  const map: Record<string, string> = {};
  const lines = text.split("\n");
  for (let i = 0; i < lines.length; i++) {
    const line = (lines[i] ?? "").trim();
    if (line === "") {
      continue;
    }
    const cut = line.indexOf("=");
    const name = cut > 0 ? line.slice(0, cut).trim() : "";
    if (!/^[a-zA-Z][a-zA-Z0-9_]*$/.test(name)) {
      return { line: i + 1 };
    }
    map[name] = line.slice(cut + 1).trim();
  }
  return { map };
}

/** A JSON object someone typed, or undefined when it isn't one; blank is an empty object. */
export function objectOf(text: string): Record<string, unknown> | undefined {
  if (text.trim() === "") {
    return {};
  }
  try {
    const value: unknown = JSON.parse(text);
    return typeof value === "object" && value !== null && !Array.isArray(value)
      ? (value as Record<string, unknown>)
      : undefined;
  } catch {
    return undefined;
  }
}

/** An object as JSON to edit, or nothing for an empty one. */
export function jsonOf(value: Record<string, unknown> | undefined): string {
  return value && Object.keys(value).length > 0 ? JSON.stringify(value, null, 2) : "";
}

/** Words separated by commas, spaces or lines, without blanks. */
export function wordsOf(text: string): string[] {
  return text
    .split(/[\s,]+/)
    .map((w) => w.trim())
    .filter((w) => w !== "");
}

/** The kind of recipient, by the one field it gives. */
export type RecipientType = "email" | "person" | "channel";

export function recipientType(r: Recipient): RecipientType {
  // A row just added names its type with an empty value.
  return r.person !== undefined ? "person" : r.channel !== undefined ? "channel" : "email";
}

export function recipientValue(r: Recipient): string {
  return r.person ?? r.channel ?? r.email ?? "";
}

export function recipient(type: RecipientType, value: string): Recipient {
  return { [type]: value.trim() };
}

/**
 * The recipients a workflow of a scope may have: notification channels are
 * the server's, and a reseller's workflow tells people rather than addresses.
 */
export function recipientTypes(level: string | undefined): readonly RecipientType[] {
  switch (level) {
    case "server":
      return ["email", "person", "channel"];
    case "reseller":
      return ["person"];
    default:
      return ["email", "person"];
  }
}

type ActionStep = NonNullable<Step["action"]>;

/** What an action step sends for its operation: a field left from another operation would be refused. */
export function actionFields(a: ActionStep): ActionStep {
  const { resource, input, spec, name, scope, ...rest } = a;
  const out: ActionStep = { ...rest };
  if (a.op !== "create" && resource) {
    out.resource = resource;
  }
  if (a.op === "create" && scope?.trim()) {
    out.scope = scope.trim();
  }
  if (a.op === "action") {
    out.name = name ?? "";
    if (input && Object.keys(input).length > 0) {
      out.input = input;
    }
  }
  if ((a.op === "create" || a.op === "update") && spec) {
    out.spec = spec;
  }
  return out;
}

/** Removes what a step's type doesn't use and settings left blank, before the change is sent. */
export function cleanStep(step: Step): Step {
  const clean: Step = { id: step.id, type: step.type };
  if (step.name?.trim()) {
    clean.name = step.name.trim();
  }
  if (step.if?.trim()) {
    clean.if = step.if.trim();
  }
  const own = step.type === "action" && step.action ? actionFields(step.action) : step[step.type];
  if (own) {
    Object.assign(clean, { [step.type]: own });
  }
  if (step.set && Object.keys(step.set).length > 0) {
    clean.set = step.set;
  }
  if (step.retry && step.retry.attempts > 1) {
    clean.retry = step.retry;
  }
  if (step.timeoutSeconds) {
    clean.timeoutSeconds = step.timeoutSeconds;
  }
  if (step.continueOnError) {
    clean.continueOnError = true;
  }
  return clean;
}

/** The workflow's settings as the change sends them. */
export function cleanSpec(spec: WorkflowSpec): WorkflowSpec {
  const clean: WorkflowSpec = {
    ...spec,
    name: spec.name.trim(),
    steps: (spec.steps ?? []).map(cleanStep),
    triggers: (spec.triggers ?? []).map((t) => {
      const { events, ...rest } = t;
      return t.type === "event" ? { ...rest, events: events ?? [] } : rest;
    }),
  };
  if (!clean.description?.trim()) {
    delete clean.description;
  }
  if (clean.variables && Object.keys(clean.variables).length === 0) {
    delete clean.variables;
  }
  if (clean.inputs && clean.inputs.length === 0) {
    delete clean.inputs;
  }
  if (clean.onFailure && clean.onFailure.length === 0) {
    delete clean.onFailure;
  }
  if (!clean.timeoutMinutes) {
    delete clean.timeoutMinutes;
  }
  if (clean.identity && (clean.identity.permissions ?? []).length === 0 && !clean.identity.owner) {
    delete clean.identity;
  }
  if (clean.concurrency && !clean.concurrency.limit && !clean.concurrency.whenBusy) {
    delete clean.concurrency;
  }
  return clean;
}

/** A workflow to start from: run by hand, with no steps yet. */
export function blankSpec(): WorkflowSpec {
  return { name: "", triggers: [{ id: "manual", type: "manual" }], steps: [] };
}

/** Where in the editor a field the panel refused is: a step, trigger or input by its place, or the workflow. */
export interface ProblemPlace {
  part?: "step" | "trigger" | "input";
  number?: number;
  field: string;
}

/** Places a refused field's location, such as body.spec.steps[2].notify.title. */
export function problemPlace(location: string): ProblemPlace {
  const path = location.replace(/^body\./, "").replace(/^spec\./, "");
  const match = /^(steps|triggers|inputs)\[(\d+)\]\.?(.*)$/.exec(path);
  if (!match) {
    return { field: path };
  }
  const parts = { steps: "step", triggers: "trigger", inputs: "input" } as const;
  return {
    part: parts[match[1] as keyof typeof parts],
    number: Number(match[2]) + 1,
    field: match[3] ?? "",
  };
}

/** The step IDs a condition may go to: those after it, as runs only go forward. */
export function laterSteps(steps: readonly Step[], index: number): string[] {
  return steps.slice(index + 1).map((s) => s.id);
}
