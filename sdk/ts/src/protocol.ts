/**
 * The bodies of the add-on protocol, as spec/addon-protocol.json describes
 * them. Settings, inputs and outputs whose shape depends on a kind or a
 * capability are JSON values; the types that carry a resource's settings
 * take the shape an add-on knows them by as a type parameter.
 */
import { STATUS_CODES } from "node:http";

/** A JSON value. */
export type JSONValue = null | boolean | number | string | JSONValue[] | JSONObject;

/** A JSON object. */
export type JSONObject = { [key: string]: JSONValue };

/** Who makes a change, and through what. */
export interface Actor {
  /** What acted: a person, an API token, an automation, an add-on, the assistant or Racksail itself. */
  type: string;
  /** The user, token, automation or add-on; absent for Racksail itself. */
  id?: string;
  /** A username, or a token's or an add-on's name. */
  name: string;
  /** The surface it came through, such as the panel's pages, the racksail command or the API. */
  source: string;
  /** The person responsible when something acted for them. */
  user?: string;
  userName?: string;
  /** The address it came from. */
  ip?: string;
  /** Who was viewing the panel as the person. */
  impersonator?: string;
  impersonatorName?: string;
  /**
   * The permission names and patterns an API token was narrowed to, such as
   * `dns.*` or `*.read`, which the add-on's routes and screens hold the token
   * to; absent when it wasn't narrowed. Only requests for routes and screens
   * carry them.
   */
  permissions?: string[];
}

/** Who a resource belongs to: the server, or a reseller or an account by its ID. */
export interface Scope {
  level: string;
  id?: string;
}

/** Who contributed to a change set: a request, a hook, a rule, an add-on, a module or Racksail itself. */
export interface Source {
  type: string;
  /** Which contributor it was, such as an add-on's ID. */
  name?: string;
  /** The hook point the contribution came through. */
  hook?: string;
  /** How people know the contributor, such as an add-on's name and version or a module's name. */
  label?: string;
}

/** What a change does to one field of a resource's settings. */
export interface FieldDiff {
  /** The field, with dots and indexes, such as domains[0]. */
  path: string;
  op: "add" | "remove" | "replace";
  before?: JSONValue;
  after?: JSONValue;
  /** Sensitive fields hold secrets, whose values the diff leaves out. */
  sensitive?: boolean;
}

/** Something applying a change set does to the machine or to a service outside it, as the preview lists it. */
export interface Effect {
  /** What kind of change it is, such as network, file or package. */
  type: string;
  /** What happens, such as install, open, start, write or update. */
  action: string;
  /** What changes: a package, a port such as tcp/443, a unit, a path or a service. */
  target: string;
  detail?: string;
  source?: string;
  downloadBytes?: number;
  diskBytes?: number;
  memoryBytes?: number;
  destructive?: boolean;
  /** Who added the effect when it wasn't the requested change itself; the panel fills it in. */
  contributor?: string;
}

/** A check that confirms an action's steps worked. */
export interface HealthCheck {
  name: string;
  type: string;
  target: string;
  expect?: string;
  /** How long the check keeps trying, in nanoseconds. */
  timeout?: number;
}

/** One operation of the panel's agent, as plans list them. */
export interface Step {
  op: string;
  title?: string;
  input: JSONObject;
}

/** What an operation of the agent changed. */
export interface StepOutcome {
  changed: boolean;
  effects?: Effect[];
}

/** What one step of a plan returned. */
export interface StepResult {
  step: Step;
  result?: StepOutcome;
  output?: JSONValue;
}

/** What a change does to a resource. */
export type Op = "create" | "update" | "delete" | "action";

/** One change of a change set; S is the shape of the resource's settings. */
export interface ResourceChange<S = JSONObject> {
  op: Op;
  kind: string;
  id: string;
  scope: Scope;
  /** The cluster server the resource is on; absent for the panel's own. */
  server?: string;
  /** The action a change takes, and its input. */
  action?: string;
  input?: JSONValue;
  /** The settings before and after the change, as far as the add-on may read them. Secret fields hold references. */
  before?: S;
  after?: S;
  labels?: Record<string, string>;
  labelsBefore?: Record<string, string>;
  diff?: FieldDiff[];
  revision?: number;
  source: Source;
  /** How far carrying out the change got: started while it runs or after it failed, done once it is in place; left out until it starts. */
  state?: "started" | "done";
  steps?: Step[];
  checks?: HealthCheck[];
  output?: JSONValue;
}

/** What a hook or an add-on added to a change set. */
export interface Contribution {
  source: Source;
  summary: string;
  changes?: number[];
  effects?: number[];
}

/** A field two contributors change. */
export interface Conflict {
  resource: string;
  path: string;
  sources: Source[];
  message: string;
}

/** What applying a change set costs, all told. */
export interface Estimate {
  downloadBytes: number;
  diskBytes: number;
  memoryBytes: number;
}

/** A snapshot taken before a change set was applied. */
export interface Snapshot {
  source: string;
  path: string;
}

/** How much a change set risks, from read to critical. */
export type Risk = "read" | "low" | "medium" | "high" | "critical";

/** A set of changes as the change pipeline plans, previews and applies it. */
export interface ChangeSet<S = JSONObject> {
  id: string;
  title: string;
  actor?: Actor;
  changes: ResourceChange<S>[];
  effects: Effect[];
  contributions?: Contribution[];
  conflicts?: Conflict[];
  risk: Risk;
  estimate: Estimate;
  snapshot?: boolean;
  snapshots?: Snapshot[];
  dryRun?: boolean;
  /** Planned, applying, applied, failed or undone. */
  state: string;
  job?: string;
  error?: string;
  undoOf?: string;
  changedSince?: string[];
  createdAt: string;
  appliedAt?: string;
}

/** The generated configuration of a service, which system hooks patch. */
export interface ConfigPatch {
  service: string;
  config: JSONObject;
}

/** The levels of hooks, as calls and manifests name them. */
export type HookLevel = "observe" | "validate" | "modify" | "system";

/** What the panel posts to /hooks/{point}. */
export interface HookBody<S = JSONObject> {
  point: string;
  kind: HookLevel;
  actor?: Actor;
  changeSet?: ChangeSet<S>;
  /** The index of the change a validate hook judges. */
  change?: number;
  /** The indexes of the changes a modify or observe hook is called for. */
  changes?: number[];
  config?: ConfigPatch;
  /** What a point outside the change pipeline is about. */
  data?: JSONValue;
}

/** What a hook answers. */
export interface HookReply<S = JSONObject> {
  deny?: boolean;
  reason?: string;
  changeSet?: ChangeSet<S>;
  config?: JSONObject;
}

/** What the add-on answers for its health. */
export interface Health {
  status: "ok" | "degraded";
  version: string;
  apiVersion: string;
}

/** A resource of a kind the add-on adds, as a plan or an apply gets it. */
export interface KindResource<S = JSONObject> {
  id: string;
  kind: string;
  scope: Scope;
  labels?: Record<string, string>;
  generation: number;
  spec: S;
  status?: JSONObject;
  /** The resource is being deleted. */
  deleted?: boolean;
}

/** The action a plan or an apply is for, with its input. */
export interface KindAction {
  name: string;
  input?: JSONValue;
}

/** What the panel posts to /kinds/{kind}/plan and /kinds/{kind}/apply. */
export interface KindCall<S = JSONObject> {
  resource: KindResource<S>;
  action?: KindAction;
  /** The add-on's own directory, where every step's path lies. */
  dir: string;
  /** What the plan's steps returned, for an apply. */
  results?: StepResult[];
}

/** A plan of a resource: the steps the agent runs, and what applying does beyond them, for the preview. */
export interface KindPlan {
  steps?: Step[];
  effects?: Effect[];
  /** For an action that changes the resource's settings, its new settings. */
  spec?: JSONObject;
}

/** The answer once a plan's steps ran. */
export interface KindApplied {
  /** The kind's own status fields. */
  status?: JSONObject;
  /** What an action returned. */
  output?: JSONValue;
}

/** A problem with one field of a request. */
export interface FieldProblem {
  code: string;
  message: string;
  location?: string;
  params?: JSONObject;
  value?: JSONValue;
}

/** An error answer, as RFC 9457 problem details with a stable code. */
export interface Problem {
  type?: string;
  title: string;
  status: number;
  detail: string;
  instance?: string;
  /** A stable code in the form <area>.<snake_case>, such as addon.no_hook. */
  code: string;
  params?: JSONObject;
  errors?: FieldProblem[];
}

/** Returns problem details as the panel reads them: a title, the status, a stable code and the detail it shows. */
export function problem(status: number, code: string, detail: string): Problem {
  return { title: STATUS_CODES[status] ?? "Error", status, code, detail };
}

/** Headers the panel sends with its calls. */
export const headers = {
  /** The hook API version the panel speaks. */
  api: "racksail-hook-api",
  /** Who asks for a route or a screen, as JSON. */
  actor: "racksail-actor",
  /** The ID of the panel request a route or screen request comes from. */
  requestId: "racksail-request-id",
  /** The address of the frame a screen shows in. */
  frameBase: "racksail-frame-base",
  /** The nonce a screen's inline scripts run with. */
  nonce: "racksail-nonce",
} as const;

/** Reports whether a value is a JSON object, as opposed to an array, null or a scalar. */
export function isObject(v: JSONValue | undefined): v is JSONObject;
export function isObject(v: unknown): v is { [key: string]: unknown };
export function isObject(v: unknown): boolean {
  return typeof v === "object" && v !== null && !Array.isArray(v);
}
