/**
 * Serves the add-on protocol on a Unix socket: health, hooks of every kind,
 * the methods of capabilities, the plans and applies of kinds, and routes
 * and screens.
 */
import { existsSync, unlinkSync } from "node:fs";
import { createServer, type IncomingHttpHeaders, type IncomingMessage, type Server, type ServerResponse } from "node:http";
import { isIP } from "node:net";
import { checkSteps } from "./kinds.ts";
import type { Capability, HookDecl, KindDecl, Manifest, ManifestInput, RouteDecl } from "./manifest.ts";
import { apiVersions, levels, matchPoint, permissionFields, topFields, validateManifest } from "./manifest.ts";
import { connectPanel, NoPanelError, type Panel } from "./panel.ts";
import type {
  Actor, ChangeSet, Effect, HookBody, HookLevel, JSONObject, JSONValue, KindApplied, KindCall, KindPlan, ResourceChange, Scope,
} from "./protocol.ts";
import { headers, isObject, problem } from "./protocol.ts";
import { dumpYAML } from "./yaml.ts";

/** The most the panel sends in one call or request; a change set is far smaller. */
export const maxCall = 8 << 20;

/**
 * An error the panel shows as the add-on's answer. code is a stable code in
 * the form <add-on>.<snake_case>, such as cloudflare.token_refused.
 */
export class AddonError extends Error {
  readonly status: number;
  readonly code: string;
  constructor(detail: string, status = 502, code = "addon.failed") {
    super(detail);
    this.status = status;
    this.code = code;
  }
}

/** Returns the error for something the add-on depends on that didn't work, such as a service that doesn't answer. */
export function failed(detail: string, code = "addon.failed"): AddonError {
  return new AddonError(detail, 502, code);
}

/** Returns the error for settings or input that can't work. */
export function invalid(detail: string, code = "addon.invalid"): AddonError {
  return new AddonError(detail, 422, code);
}

const badCall = (detail: string) => new AddonError(detail, 400, "addon.bad_call");

/** A validate hook's refusal, with the reason shown to the person making the change. */
export class Denied extends Error {
  readonly reason: string;
  constructor(reason: string) {
    super(reason);
    this.reason = reason;
  }
}

/** Returns a validate hook's refusal, to throw. */
export function deny(reason: string): Denied {
  return new Denied(reason);
}

/** A change a modify hook adds: a create, an update or a delete, as far as the add-on may write. */
export interface NewChange<S = JSONObject> {
  op: "create" | "update" | "delete";
  kind: string;
  /** The resource; left out of a create, the panel names it. */
  id?: string;
  scope?: Scope;
  after?: S;
  labels?: Record<string, string>;
}

/**
 * A hook call: the point, who makes the change, the change set with only
 * what the add-on may read, and data at points outside the pipeline. S is
 * the shape of the settings of the resources it changes.
 */
export class HookCall<S = JSONObject> {
  readonly point: string;
  readonly kind: HookLevel;
  readonly actor: Actor | undefined;
  readonly changeSet: ChangeSet<S> | undefined;
  /** What a point outside the change pipeline is about, such as the backup that ran. */
  readonly data: JSONValue | undefined;
  /** The indexes in the change set of the changes the hook is called for. */
  readonly indexes: readonly number[];
  /** The changes the hook is called for; a modify hook changes their settings in place. */
  readonly changes: ResourceChange<S>[];
  /** The change a validate hook judges. */
  readonly change: ResourceChange<S> | undefined;
  /** The service whose configuration a system hook patches. */
  readonly service: string;
  /** The configuration a system hook patches in place. */
  readonly config: JSONObject;
  /**
   * Aborts when the hook's time is up: once an observe hook has run for
   * the add-on's observeTimeoutMs, and once the panel stops waiting for a
   * validate, modify or system hook. Pass it on, as to fetch, so that what
   * the hook waits for stops with it.
   */
  readonly signal: AbortSignal;

  constructor(body: HookBody<S>, signal: AbortSignal = new AbortController().signal) {
    this.signal = signal;
    this.point = body.point;
    this.kind = body.kind;
    this.actor = body.actor;
    this.changeSet = body.changeSet;
    this.data = body.data;
    const all = this.changeSet?.changes ?? [];
    this.indexes = (body.changes ?? []).filter((i) => Number.isInteger(i) && i >= 0 && i < all.length);
    this.changes = this.indexes.flatMap((i) => all[i] ?? []);
    this.change = typeof body.change === "number" ? all[body.change] : undefined;
    const config = body.config;
    this.service = config?.service ?? "";
    this.config = config && isObject(config.config) ? config.config : {};
  }

  /**
   * Adds a change to the change set, from a modify hook, which the preview
   * labels as the add-on's. The panel checks it against what the add-on may
   * write.
   */
  add(change: NewChange<S>): void {
    if (!this.changeSet) throw new Error("only a modify hook called with a change set can add changes");
    const added: ResourceChange<S> = { id: "", scope: { level: "server" }, source: { type: "addon" }, ...change };
    this.changeSet.changes.push(added);
  }

  /** Adds an effect to the change set, from a modify hook, such as a call the add-on makes to an outside service once the change is applied. */
  addEffect(effect: Effect): void {
    if (!this.changeSet) throw new Error("only a modify hook called with a change set can add effects");
    (this.changeSet.effects ??= []).push(effect);
  }
}

/** Options of a validate or modify hook. */
export interface HookOptions {
  /** Orders hooks at one point; lower runs first. */
  priority?: number;
  /** How long the panel waits for the hook, ten seconds at most. */
  deadlineMs?: number;
  /** What the panel does when the hook fails: block the change, or allow it. */
  failureMode?: "allow" | "block";
  /** Marks a hook that guards security, which the panel won't let fail open. */
  security?: boolean;
}

/** A request for a route or a screen, with who asks. */
export interface AddonRequest {
  readonly method: string;
  /** The path under the add-on's routes or screens, such as /sites/site_01/hello. */
  readonly path: string;
  readonly query: URLSearchParams;
  /** The parts of the path a route's {name}s stand for, by name. */
  readonly params: Record<string, string>;
  readonly headers: IncomingHttpHeaders;
  /** Who asks, as the panel signed them in. */
  readonly actor: Actor | undefined;
  /** The ID of the panel request this one comes from. */
  readonly requestId: string;
  /** For a screen, the address of the frame it shows in, ending in a slash. */
  readonly frameBase: string;
  /** For a screen, the nonce its inline scripts run with. */
  readonly nonce: string;
  readonly body: Buffer;
  /** Returns the body decoded from JSON as T, or undefined when there is none; a body that isn't JSON is a bad request. */
  json<T = JSONValue>(): T | undefined;
}

/**
 * An answer to a route or a screen with a status, a body and its type, as
 * opposed to JSON data, which is answered with 200 as it is.
 */
export class Reply {
  readonly status: number;
  readonly body: Buffer;
  readonly contentType: string;
  readonly headers: Readonly<Record<string, string>>;

  constructor(status: number, body: string | Uint8Array = "", contentType = "text/plain; charset=utf-8", extra: Record<string, string> = {}) {
    this.status = status;
    this.body = Buffer.from(body);
    this.contentType = contentType;
    this.headers = { ...extra };
  }

  /** Returns a reply of value as JSON, with a status other than 200, such as 201 for something created. */
  static json(status: number, value: unknown): Reply {
    return new Reply(status, JSON.stringify(value), status >= 400 ? "application/problem+json" : "application/json");
  }

  /** Returns a reply of an HTML page. */
  static html(page: string, status = 200): Reply {
    return new Reply(status, page, "text/html; charset=utf-8");
  }
}

/** What answers a route or a screen: a Reply, or anything else, which is answered as JSON. */
export type RouteHandler = (req: AddonRequest) => unknown;

/** A method of a capability, called with the settings an admin saved and what the method takes. */
export type Method = (settings: JSONObject, input: JSONValue) => unknown;

/** A record as a DNS provider holds it: names fully qualified without the final dot, and the value as a zone file writes it. */
export interface DNSRecord {
  name: string;
  type: string;
  /** In seconds; the zone's default when left out. */
  ttl?: number;
  value: string;
}

/** The records of one name and type. */
export interface DNSRecordSet {
  name: string;
  type: string;
  ttl?: number;
  values: string[];
}

/** A DNS service outside Racksail holding zones. Names are fully qualified, in lowercase, without the final dot. */
export interface DNSProvider {
  /** Lists the zones the provider's account holds. */
  zones(): Promise<string[]> | string[];
  /** Lists every record of a zone. */
  records(zone: string): Promise<DNSRecord[]> | DNSRecord[];
  /** Makes the records of one name and type the values given, replacing what is there; no values removes them. */
  setRecords(zone: string, set: DNSRecordSet): Promise<void> | void;
}

/** Who a sign-in provider says someone is. subject never changes for the person at the provider, unlike a username or an email address. */
export interface Identity {
  subject: string;
  username?: string;
  name?: string;
  email?: string;
  groups?: string[];
  /** When the person last signed in at the provider, as an OpenID Connect ID token's auth_time says, for providers that know. The panel checks it when someone confirms it's them there. */
  signedInAt?: Date;
}

/** What a sign-in provider answers: who the person is, or a refusal with the reason the person is shown. */
export interface SignIn {
  identity?: Identity;
  refused?: boolean;
  reason?: string;
}

/** A sign-in provider that checks usernames and passwords people type on the panel's own sign-in screen, such as a directory. */
export interface PasswordSignIn {
  checkPassword(username: string, password: string): Promise<SignIn> | SignIn;
}

/** Where a sign-in on the provider's own page starts: where to send the browser, and what the panel keeps until it comes back. */
export interface SignInStart {
  redirect: string;
  state: Uint8Array;
}

/**
 * A sign-in provider that signs people in on its own page. The panel keeps
 * the state begin returns until the browser comes back to callback, and
 * hands it to complete with the query the browser came back with.
 */
export interface RedirectSignIn {
  begin(callback: string): Promise<SignInStart> | SignInStart;
  /**
   * begin, having the person sign in again rather than let a session they
   * still have at the provider answer for them, which the panel asks for
   * when someone confirms it's them there. complete then says when they
   * signed in, in identity.signedInAt; the panel refuses an identity that
   * doesn't. Providers that can't leave it out.
   */
  beginFresh?(callback: string): Promise<SignInStart> | SignInStart;
  complete(state: Uint8Array, callback: string, query: Record<string, string[]>): Promise<SignIn> | SignIn;
}

/** A sign-in provider, which signs people in with a password or on its own page. */
export type SignInProvider = PasswordSignIn | RedirectSignIn;

/** Returns a sign-in provider's answer for someone it knows. */
export function signIn(subject: string, more: Omit<Identity, "subject"> = {}): SignIn {
  const identity: Identity = { subject };
  if (more.username) identity.username = more.username;
  if (more.name) identity.name = more.name;
  if (more.email) identity.email = more.email;
  if (more.groups?.length) identity.groups = [...more.groups];
  if (more.signedInAt) identity.signedInAt = more.signedInAt;
  return { identity };
}

/** Returns a sign-in provider's refusal, such as for a wrong password, with the reason the person is shown. */
export function refuse(reason: string): SignIn {
  return { refused: true, reason };
}

/** Who a second step checks. */
export interface MFAUser {
  id: string;
  username: string;
  name?: string;
  email?: string;
}

/** What a second step asks of the person: a prompt, whether they type an answer, and what the panel keeps for the answer's check. */
export interface MFAChallenge {
  prompt: string;
  input: boolean;
  state?: Uint8Array;
}

/** The result of checking a second step. */
export type MFAResult = "passed" | "pending" | "failed";

/** The second step passed. */
export const mfaPassed: MFAResult = "passed";
/** The person hasn't answered the second step yet. */
export const mfaPending: MFAResult = "pending";
/** The second step failed. */
export const mfaFailed: MFAResult = "failed";

/** A second step for signing in, such as a push to a phone. */
export interface SecondStep {
  challenge(user: MFAUser): Promise<MFAChallenge> | MFAChallenge;
  /** Returns passed, pending while the person hasn't answered yet, or failed. */
  verify(user: MFAUser, state: Uint8Array, response: string): Promise<MFAResult> | MFAResult;
}

/** Something that happened in the panel, as notifications carry it. */
export interface NotificationEvent {
  id: string;
  type: string;
  time: string;
  severity: string;
  subject?: string;
  kind?: string;
  scope: Scope;
  actor?: Actor;
  changeSet?: string;
  job?: string;
  message: string;
  data?: JSONValue;
}

/** A notification to deliver. */
export interface Message {
  /** The same on every attempt to deliver the message, so repeats can be dropped. */
  id?: string;
  title: string;
  body: string;
  /** Info, notice, warning, error or critical. */
  severity: string;
  url?: string;
  actionLabel?: string;
  event?: NotificationEvent;
  digest?: Message[];
  locale?: string;
  theme?: string;
  brand?: string;
  replyTo?: string;
}

/** Delivers notifications to one destination. */
export interface Notifier {
  send(message: Message): Promise<void> | void;
}

/** One round of a conversation the assistant has, for a model: the conversation so far and the tools the model may call. */
export interface AIChatRequest {
  /** The model, by the name the provider gives it. */
  model: string;
  /** The instructions the model follows. */
  system?: string;
  /** The conversation so far, oldest first. */
  messages: AIMessage[];
  tools?: AITool[];
  /** The most tokens the answer may take. */
  maxTokens: number;
}

/** One message of a conversation: the person's, the model's with the tools it called, or a tool's result, which toolCallId and name say the call of. */
export interface AIMessage {
  role: "user" | "assistant" | "tool";
  content?: string;
  toolCalls?: AIToolCall[];
  toolCallId?: string;
  name?: string;
}

/** A model's call of a tool, with its arguments as a JSON object. */
export interface AIToolCall {
  id: string;
  name: string;
  arguments: JSONObject;
}

/** A tool a model may call, with the JSON Schema of its arguments. */
export interface AITool {
  name: string;
  description?: string;
  schema: JSONValue;
}

/** A model's whole answer to a round: what it wrote, the tools it calls, of those the round offers and each with an ID of its own, and what the round cost. */
export interface AIChatAnswer {
  text?: string;
  toolCalls?: AIToolCall[];
  usage: AIUsage;
  /** Why the model stopped, as the provider puts it. */
  stop?: string;
}

/** What a round cost, in tokens. */
export interface AIUsage {
  input: number;
  output: number;
}

/** A model provider the assistant asks. */
export interface AIProvider {
  /** Answers one round of a conversation. */
  chat(request: AIChatRequest): Promise<AIChatAnswer> | AIChatAnswer;
}

/** What happened to an account a billing system bills, as the hosting module tells it: an account opened, suspended or moved to another plan, a limit reached, or a month's usage. */
export interface BillingNotice {
  /** The same every time the notice is sent, so repeats can be dropped. */
  id: string;
  /** The hosting module's event, such as hosting.customer.suspended, or hosting.usage.monthly for a month's usage. */
  event: string;
  /** When it happened, in RFC 3339. */
  time: string;
  account: BillingAccount;
  /** The code of the plan the account is on. */
  plan?: string;
  /** Why it happened, such as over_limit for a suspension. */
  reason?: string;
  usage?: BillingUsage[];
  /** The month a usage report covers. */
  period?: BillingPeriod;
}

/** An account the way both sides know it: customer and service are the billing system's own references, as it gave them when it opened the account. */
export interface BillingAccount {
  id: string;
  slug: string;
  customer?: string;
  service?: string;
}

/** An account's usage on one meter, such as hosting.bandwidth; limit is the plan's, left out when there is none. */
export interface BillingUsage {
  meter: string;
  unit: "count" | "bytes" | "bytes-per-month" | "per-hour";
  value: number;
  limit?: number;
}

/** The stretch of time a report covers, in RFC 3339, end not included. */
export interface BillingPeriod {
  start: string;
  end: string;
}

/** A billing system the hosting module keeps informed about the accounts it bills. */
export interface BillingSystem {
  notify(notice: BillingNotice): Promise<void> | void;
}

/** A movable address at a hosting provider, or the network of a floating IPv6 block, with the provider's ID of the server it is routed to. */
export interface FailoverAddress {
  address: string;
  target?: string;
  id?: string;
}

/**
 * An account at a hosting provider whose floating or failover addresses can
 * be routed to any of its servers, which go by the provider's IDs of them.
 */
export interface FailoverIPs {
  /** Lists the account's movable addresses, each once. */
  list(): Promise<FailoverAddress[]> | FailoverAddress[];
  /** Routes an address to a server. */
  route(address: string, server: string): Promise<void> | void;
}

/** Where the add-on reports what goes wrong; the console by default, which systemd's journal keeps. */
export interface Logger {
  warn(message: string): void;
  error(message: string, error?: unknown): void;
}

type Opener<T> = (settings: JSONObject) => Promise<T> | T;

type HookEntry = { decl: HookDecl; run: (body: HookBody, signal: AbortSignal) => Promise<HookCall<unknown>> };
type KindEntry = { decl: KindDecl; plan: (call: KindCall) => unknown; apply: (call: KindCall) => unknown };
type RouteEntry = { decl: RouteDecl; fn: RouteHandler };

/** Returns the parts of a path by name when a route's pattern covers it, where {name} stands for one part; otherwise undefined. */
export function matchRoute(pattern: string, path: string): Record<string, string> | undefined {
  const want = pattern.replace(/^\/+|\/+$/g, "").split("/");
  const got = path.replace(/^\/+|\/+$/g, "").split("/");
  if (want.length !== got.length) return undefined;
  const params: Record<string, string> = {};
  for (const [i, w] of want.entries()) {
    const g = got[i] ?? "";
    if (w.startsWith("{") && w.endsWith("}") && g) {
      try {
        params[w.slice(1, -1)] = decodeURIComponent(g);
      } catch {
        return undefined;
      }
    } else if (w !== g) return undefined;
  }
  return params;
}

function strict(raw: JSONValue, known: readonly string[], what: string): JSONObject {
  if (raw === null) return {};
  if (!isObject(raw)) throw invalid(`${what} can't be read: it isn't an object`);
  const unknown = Object.keys(raw).filter((k) => !known.includes(k)).sort();
  if (unknown.length) throw invalid(`${what} can't be read: it has ${unknown.join(", ")}, which the method doesn't take`);
  return raw;
}

function str(input: JSONObject, key: string, what: string): string {
  const v = input[key] ?? "";
  if (typeof v !== "string") throw invalid(`${what} can't be read: ${key} isn't a string`);
  return v;
}

function unbase64(value: string, what: string): Uint8Array {
  if (value.length % 4 !== 0 || !/^[A-Za-z0-9+/]*={0,2}$/.test(value)) throw invalid(`${what} isn't base64`);
  return new Uint8Array(Buffer.from(value, "base64"));
}

function recordSet(v: JSONValue | undefined): DNSRecordSet {
  const set = strict(v ?? {}, ["name", "type", "ttl", "values"], "the record set");
  const values = set["values"] ?? [];
  if (!Array.isArray(values) || !values.every((x) => typeof x === "string")) throw invalid("the record set can't be read: values isn't a list of strings");
  const out: DNSRecordSet = { name: str(set, "name", "the record set"), type: str(set, "type", "the record set"), values: values as string[] };
  const ttl = set["ttl"];
  if (ttl !== undefined && ttl !== null) {
    if (typeof ttl !== "number" || !Number.isInteger(ttl) || ttl < 0) throw invalid("the record set can't be read: ttl isn't a number of seconds");
    if (ttl) out.ttl = ttl;
  }
  return out;
}

/**
 * An add-on: its manifest, and what it answers on its socket. Each
 * registration adds itself to the manifest with the hook level it needs.
 */
export class Addon {
  /** The panel's API, as the add-on; run connects it from the environment. */
  panel: Panel | undefined;
  /** Says whether the add-on can take calls, for its health: it throws when the add-on can't. */
  check: (() => Promise<void> | void) | undefined;
  /** Where the add-on reports what goes wrong. */
  log: Logger = { warn: (m) => console.warn(m), error: (m, e) => console.error(m, e ?? "") };
  /**
   * How long an observe hook may run, a minute as in the other SDKs: its
   * call's signal aborts then, and the add-on stops waiting for it, so a
   * hook stuck on a slow service never keeps it from stopping.
   */
  observeTimeoutMs = 60_000;
  #manifest: ManifestInput;
  #hooks: HookEntry[] = [];
  #provides = new Map<string, Map<string, Method>>();
  #kinds = new Map<string, KindEntry>();
  #routes: RouteEntry[] = [];
  #screens: RouteHandler | undefined;
  #pending = new Set<Promise<void>>();

  constructor(manifest: ManifestInput) {
    this.#manifest = structuredClone(manifest);
  }

  #hook<S>(kind: HookLevel, point: string, fn: (call: HookCall<S>) => unknown, opts: HookOptions = {}): void {
    const decl: HookDecl = { point, kind };
    if (opts.priority) decl.priority = opts.priority;
    if (opts.deadlineMs) decl.deadline = opts.deadlineMs % 1000 === 0 ? `${opts.deadlineMs / 1000}s` : `${opts.deadlineMs}ms`;
    if (opts.failureMode) decl.failureMode = opts.failureMode;
    if (opts.security) decl.security = true;
    const run = async (body: HookBody, signal: AbortSignal): Promise<HookCall<unknown>> => {
      // The body comes from the panel as JSON; S is the shape the add-on
      // knows the settings by.
      const call = new HookCall<S>(body as unknown as HookBody<S>, signal);
      await fn(call);
      return call;
    };
    this.#hooks.push({ decl, run });
  }

  /**
   * Registers a validate hook: it returns to allow the change, and throws
   * deny(reason) to refuse it. Two validate hooks may not cover the same
   * point: declare one, and tell the points apart by call.point.
   */
  validate<S = JSONObject>(point: string, fn: (call: HookCall<S>) => unknown, opts?: HookOptions): void {
    this.#hook("validate", point, fn, opts);
  }

  /** Registers a modify hook: it changes the settings of call.changes in place, or adds changes and effects with call.add and call.addEffect. */
  modify<S = JSONObject>(point: string, fn: (call: HookCall<S>) => unknown, opts?: HookOptions): void {
    this.#hook("modify", point, fn, opts);
  }

  /** Registers an observe hook, which the add-on answers at once and runs in the background. */
  observe<S = JSONObject>(point: string, fn: (call: HookCall<S>) => unknown, opts: { priority?: number } = {}): void {
    this.#hook("observe", point, fn, opts.priority ? { priority: opts.priority } : {});
  }

  /** Registers a system hook, which patches call.config in place; it names one service's configuration, without *. */
  system(point: string, fn: (call: HookCall) => unknown): void {
    this.#hook("system", point, fn);
  }

  /** Registers a method of a capability, called with the settings an admin saved and what the method takes. */
  provide(capability: Capability, method: string, fn: Method): void {
    let methods = this.#provides.get(capability);
    if (!methods) this.#provides.set(capability, (methods = new Map()));
    methods.set(method, fn);
  }

  /** Provides dns: open connects to the service with the settings an admin saved, and the panel's calls go to what it returns. */
  provideDNS(open: Opener<DNSProvider>): void {
    this.provide("dns", "zones", async (s) => ({ zones: [...(await (await open(s)).zones())] }));
    this.provide("dns", "records", async (s, i) => {
      const zone = str(strict(i, ["zone"], "the records call"), "zone", "the records call");
      return { records: [...(await (await open(s)).records(zone))] };
    });
    this.provide("dns", "set-records", async (s, i) => {
      const call = strict(i, ["zone", "set"], "the set-records call");
      const zone = str(call, "zone", "the set-records call");
      const set = recordSet(call["set"]);
      await (await open(s)).setRecords(zone, set);
      return {};
    });
  }

  /**
   * Provides auth-provider with a provider open returns: one with
   * checkPassword, for people who type a username and password on the
   * panel's own sign-in screen, or with begin and complete, for providers
   * that sign people in on their own page, and beginFresh when they can
   * have people sign in again. Checks answer signIn(...) or refuse(reason);
   * errors are for a provider that couldn't answer.
   */
  provideSignIn(open: Opener<SignInProvider>): void {
    const opened = async (settings: JSONObject, method: "checkPassword" | "begin" | "complete") => {
      const p = await open(settings);
      if (method === "checkPassword" ? !("checkPassword" in p) : !("begin" in p)) {
        const how = "begin" in p ? "signs in on its own page" : "checks passwords";
        const name = method === "checkPassword" ? "check-password" : method;
        throw invalid(`the provider doesn't answer ${name}; it ${how}`);
      }
      return p;
    };
    this.provide("auth-provider", "describe", async (s) => {
      const p = await open(s);
      if ("checkPassword" in p && typeof p.checkPassword === "function") return { method: "password" };
      if ("begin" in p && typeof p.begin === "function" && typeof p.complete === "function") {
        return typeof p.beginFresh === "function" ? { method: "redirect", fresh: true } : { method: "redirect" };
      }
      throw invalid("the provider signs in neither with a password nor on its own page");
    });
    this.provide("auth-provider", "check-password", async (s, i) => {
      const call = strict(i, ["username", "password"], "the check-password call");
      const p = (await opened(s, "checkPassword")) as PasswordSignIn;
      return p.checkPassword(str(call, "username", "the check-password call"), str(call, "password", "the check-password call"));
    });
    this.provide("auth-provider", "begin", async (s, i) => {
      const call = strict(i, ["callback", "fresh"], "the begin call");
      const fresh = call["fresh"] ?? false;
      if (typeof fresh !== "boolean") throw invalid("the begin call can't be read: fresh isn't true or false");
      const p = (await opened(s, "begin")) as RedirectSignIn;
      const callback = str(call, "callback", "the begin call");
      if (fresh && typeof p.beginFresh !== "function") throw invalid("the provider can't ask people to sign in again");
      const { redirect, state } = await (fresh && p.beginFresh ? p.beginFresh(callback) : p.begin(callback));
      return { redirect, state: Buffer.from(state).toString("base64") };
    });
    this.provide("auth-provider", "complete", async (s, i) => {
      const call = strict(i, ["state", "callback", "query"], "the complete call");
      const state = unbase64(str(call, "state", "the complete call"), "the state");
      const raw = call["query"] ?? {};
      if (!isObject(raw)) throw invalid("the complete call can't be read: query isn't an object");
      const query: Record<string, string[]> = {};
      for (const [k, v] of Object.entries(raw)) {
        if (!Array.isArray(v) || !v.every((x) => typeof x === "string")) throw invalid(`the complete call can't be read: query ${k} isn't a list of strings`);
        query[k] = v as string[];
      }
      const p = (await opened(s, "complete")) as RedirectSignIn;
      return p.complete(state, str(call, "callback", "the complete call"), query);
    });
  }

  /**
   * Provides mfa, a second step for signing in such as a push to a phone:
   * open returns what makes the challenge and verifies the answer.
   */
  provideSecondStep(open: Opener<SecondStep>): void {
    const userOf = (call: JSONObject, what: string): MFAUser => {
      const user = call["user"] ?? {};
      if (!isObject(user)) throw invalid(`${what} can't be read: user isn't an object`);
      return { ...user, id: str(user, "id", what), username: str(user, "username", what) } as MFAUser;
    };
    this.provide("mfa", "challenge", async (s, i) => {
      const call = strict(i, ["user"], "the challenge call");
      const out = await (await open(s)).challenge(userOf(call, "the challenge call"));
      const answer: { prompt: string; input: boolean; state?: string } = { prompt: out.prompt, input: out.input };
      if (out.state?.length) answer.state = Buffer.from(out.state).toString("base64");
      return answer;
    });
    this.provide("mfa", "verify", async (s, i) => {
      const call = strict(i, ["user", "state", "response"], "the verify call");
      const state = unbase64(str(call, "state", "the verify call"), "the state");
      const result: string = await (await open(s)).verify(userOf(call, "the verify call"), state, str(call, "response", "the verify call"));
      if (result !== mfaPassed && result !== mfaPending && result !== mfaFailed) {
        throw failed(`the second step answered ${JSON.stringify(result)}, which is neither passed, pending nor failed`);
      }
      return { result };
    });
  }

  /** Provides notifier, so people pick the add-on as a notification channel: open returns what delivers the messages. */
  provideNotifier(open: Opener<Notifier>): void {
    this.provide("notifier", "send", async (s, message) => {
      if (!isObject(message)) throw invalid("the message can't be read: it isn't an object");
      for (const key of ["title", "body", "severity"]) {
        if (typeof (message[key] ?? "") !== "string") throw invalid(`the message can't be read: ${key} isn't a string`);
      }
      await (await open(s)).send(message as unknown as Message);
      return {};
    });
  }

  /**
   * Provides ai: the assistant sends each round of a conversation to the
   * provider open returns. The panel refuses an answer that calls a tool the
   * round didn't offer or gives two calls one ID, and runs the calls with the
   * permissions of the person asking.
   */
  provideAI(open: Opener<AIProvider>): void {
    this.provide("ai", "chat", async (s, round) => {
      // A round may carry more than this SDK knows of, which the model does without.
      if (!isObject(round)) throw invalid("the round can't be read: it isn't an object");
      if (typeof round["model"] !== "string") throw invalid("the round can't be read: model isn't a string");
      if (!Array.isArray(round["messages"]) || !round["messages"].every(isObject)) throw invalid("the round can't be read: messages isn't a list of messages");
      if (typeof round["maxTokens"] !== "number") throw invalid("the round can't be read: maxTokens isn't a number");
      const answer = await (await open(s)).chat(round as unknown as AIChatRequest);
      const out: AIChatAnswer = { ...answer };
      if (answer.toolCalls) out.toolCalls = answer.toolCalls.map((c) => ({ ...c, arguments: c.arguments ?? {} }));
      return out;
    });
  }

  /** Provides billing: the hosting module tells the billing system open returns what happens to the accounts it bills. A notice that fails comes again later with the same id. */
  provideBilling(open: Opener<BillingSystem>): void {
    this.provide("billing", "notify", async (s, notice) => {
      // The hosting module may tell more than this SDK knows of.
      if (!isObject(notice)) throw invalid("the notice can't be read: it isn't an object");
      for (const key of ["id", "event", "time"]) {
        if (typeof notice[key] !== "string") throw invalid(`the notice can't be read: ${key} isn't a string`);
      }
      if (!isObject(notice["account"])) throw invalid("the notice can't be read: account isn't an object");
      await (await open(s)).notify(notice as unknown as BillingNotice);
      return {};
    });
  }

  /** Provides failover-ip with the provider account open returns, whose addresses the network module moves to the server it runs on. */
  provideFailoverIPs(open: Opener<FailoverIPs>): void {
    this.provide("failover-ip", "list", async (s) => ({ addresses: [...(await (await open(s)).list())] }));
    this.provide("failover-ip", "route", async (s, i) => {
      const call = strict(i, ["address", "server"], "the route call");
      const address = str(call, "address", "the route call");
      const server = str(call, "server", "the route call");
      if (!isIP(address) || !server) throw invalid("the route call needs an address and a server");
      await (await open(s)).route(address, server);
      return {};
    });
  }

  /** Adds a kind: plan returns a resource's plan, and apply what applying it gave once the plan's steps ran. */
  kind<S = JSONObject>(
    decl: KindDecl,
    plan: (call: KindCall<S>) => Promise<KindPlan> | KindPlan,
    apply: (call: KindCall<S>) => Promise<KindApplied | void> | KindApplied | void,
  ): void {
    this.#kinds.set(decl.name, {
      decl: structuredClone(decl),
      plan: (call) => plan(call as unknown as KindCall<S>),
      apply: (call) => apply(call as unknown as KindCall<S>),
    });
  }

  /**
   * Registers an API route, served under /api/v1/addons/<id>/, where {name}
   * stands for one part of the path, found in req.params. The summary
   * describes it in the panel's API documentation. The handler returns a
   * Reply, or anything else to answer as JSON.
   */
  route(method: RouteDecl["method"], path: string, summary: string, fn: RouteHandler): void {
    this.#routes.push({ decl: { method: method.toUpperCase() as RouteDecl["method"], path, summary }, fn });
  }

  /** Registers what serves the add-on's screens, under /ui/ of the frame the panel shows them in. */
  screens(fn: RouteHandler): void {
    this.#screens = fn;
  }

  /** Returns the manifest with what the add-on registered. */
  manifest(): Manifest {
    const m: { [key: string]: unknown } = { format: 1, apiVersions: [...apiVersions], ...structuredClone(this.#manifest) };
    if (this.#hooks.length) m["hooks"] = this.#hooks.map((h) => ({ ...h.decl }));
    if (this.#provides.size) m["provides"] = [...new Set([...this.#manifestProvides(), ...this.#provides.keys()])].sort();
    const used = new Set<string>(this.#hooks.map((h) => h.decl.kind));
    if (this.#kinds.size) used.add("system");
    const perms = { ...this.#manifest.permissions };
    if (used.size) perms.hooks = levels.filter((lv) => used.has(lv) || (perms.hooks ?? []).includes(lv));
    m["permissions"] = perms;
    if (this.#routes.length) m["routes"] = this.#routes.map((r) => ({ ...r.decl }));
    if (this.#kinds.size) m["kinds"] = [...this.#kinds.values()].map((k) => structuredClone(k.decl));
    const out: { [key: string]: unknown } = {};
    for (const k of [...topFields, ...Object.keys(m)]) if (k in m && !(k in out)) out[k] = m[k];
    const sorted: { [key: string]: unknown } = {};
    const p: { [key: string]: unknown } = { ...perms };
    for (const k of [...permissionFields, ...Object.keys(p)]) if (k in p && !(k in sorted)) sorted[k] = p[k];
    out["permissions"] = sorted;
    return out as unknown as Manifest;
  }

  #manifestProvides(): string[] {
    return [...(this.#manifest.provides ?? [])];
  }

  /** Returns the manifest as addon.yaml. */
  manifestYAML(): string {
    return dumpYAML(this.manifest());
  }

  /** Returns the problems the panel would find with the manifest when it installs the add-on, which it would refuse it for. */
  validateManifest(): string[] {
    return validateManifest(this.manifest());
  }

  /** Waits for observe hooks still at work, each until its time is up. */
  async wait(): Promise<void> {
    while (this.#pending.size) await Promise.allSettled([...this.#pending]);
  }

  /** Runs an observe hook in the background for as long as observeTimeoutMs allows. */
  #observe(hook: HookEntry, point: string, call: HookBody): void {
    const limit = this.observeTimeoutMs;
    const signal = AbortSignal.timeout(limit);
    let late = false;
    const timedOut = () => {
      if (late) return;
      late = true;
      this.log.warn(`an observe hook at ${point} ran for ${limit} ms, as long as observe hooks may, so the add-on stopped waiting for it`);
    };
    let timer: ReturnType<typeof setTimeout> | undefined;
    const outlived = new Promise<void>((resolve) => {
      timer = setTimeout(() => {
        timedOut();
        resolve();
      }, limit);
      // Only the hook's own work keeps the add-on running past its time.
      timer.unref();
    });
    const done = hook.run(call, signal).then(
      () => undefined,
      (e: unknown) => (signal.aborted ? timedOut() : this.log.error(`an observe hook at ${point} failed:`, e)),
    );
    const p: Promise<void> = Promise.race([done, outlived]).finally(() => {
      clearTimeout(timer);
      this.#pending.delete(p);
    });
    this.#pending.add(p);
  }

  async #answerHook(pathPoint: string, body: unknown, signal: AbortSignal): Promise<[number, unknown]> {
    if (!isObject(body)) throw badCall("The hook call isn't what the add-on protocol says: it isn't an object.");
    const kind = typeof body["kind"] === "string" ? body["kind"] : "";
    const point = typeof body["point"] === "string" && body["point"] ? body["point"] : pathPoint;
    body["point"] = point;
    let hooks: HookEntry[];
    if (kind === "system") {
      hooks = isObject(body["config"]) ? this.#hooks.filter((h) => h.decl.kind === kind && h.decl.point === point) : [];
    } else {
      hooks = this.#hooks.filter((h) => h.decl.kind === kind && matchPoint(h.decl.point, point));
    }
    const [hook, ...more] = hooks;
    if (!hook) return [404, problem(404, "addon.no_hook", `The add-on has no ${kind} hook at ${point}.`)];
    if (more.length) {
      const covering = hooks.map((h) => h.decl.point).join(" and ");
      return [500, problem(500, "addon.overlapping_hooks", `The add-on's ${kind} hooks on ${covering} all cover ${point}, so the panel calls it once for each.`)];
    }
    const cs = body["changeSet"];
    if (cs !== undefined && cs !== null && !isObject(cs)) throw badCall("The hook call isn't what the add-on protocol says: its change set isn't an object.");
    if (isObject(cs)) {
      if (!Array.isArray(cs["changes"])) cs["changes"] = [];
      if (!Array.isArray(cs["effects"])) cs["effects"] = [];
    }
    if (kind === "validate" && isObject(cs) && "change" in body) {
      const index = body["change"];
      if (typeof index !== "number" || !Number.isInteger(index) || index < 0 || index >= (cs["changes"] as unknown[]).length) {
        throw badCall("The call names a change the change set doesn't have.");
      }
    }
    if (body["changes"] !== undefined && !Array.isArray(body["changes"])) throw badCall("The hook call isn't what the add-on protocol says: its changes aren't a list.");
    const call = body as unknown as HookBody;
    if (kind === "observe") {
      this.#observe(hook, point, call);
      return [200, {}];
    }
    if (kind === "validate") {
      try {
        await hook.run(call, signal);
      } catch (e) {
        if (e instanceof Denied) return [200, { deny: true, reason: e.reason }];
        throw e;
      }
      return [200, {}];
    }
    if (kind === "modify" && !isObject(cs)) return [200, {}];
    const done = await hook.run(call, signal);
    if (kind === "system") return [200, { config: done.config }];
    return [200, { changeSet: done.changeSet }];
  }

  async #answerProvide(capability: string, method: string, body: unknown): Promise<[number, unknown]> {
    const fn = this.#provides.get(capability)?.get(method);
    if (!fn) {
      const detail = this.#provides.has(capability) ? `${capability} has no method ${method} here.` : `The add-on doesn't provide ${capability}.`;
      return [404, problem(404, "addon.no_method", detail)];
    }
    if (!isObject(body)) throw badCall("The call isn't what the add-on protocol says: it isn't an object.");
    const call = body["input"] ?? {};
    if (!isObject(call)) throw badCall("The call isn't what the add-on protocol says: its input isn't an object.");
    const settings = call["settings"] ?? {};
    if (!isObject(settings)) throw badCall("The call isn't what the add-on protocol says: its settings aren't an object.");
    const out = await fn(settings as JSONObject, (call["input"] ?? {}) as JSONValue);
    return [200, out ?? {}];
  }

  async #answerKind(kind: string, stage: string, body: unknown): Promise<[number, unknown]> {
    const entry = this.#kinds.get(kind);
    if (!entry || (stage !== "plan" && stage !== "apply")) return [404, problem(404, "addon.no_kind", `The add-on doesn't add ${kind}.`)];
    if (!isObject(body) || !isObject(body["resource"])) throw badCall("The call isn't what the add-on protocol says: it names no resource.");
    const call = body as unknown as KindCall;
    if (stage === "apply") return [200, (await entry.apply(call)) ?? {}];
    const plan = (await entry.plan(call)) ?? {};
    const steps = isObject(plan) && Array.isArray(plan["steps"]) ? (plan["steps"] as unknown[]) : [];
    const problems = checkSteps(typeof call.dir === "string" ? call.dir : "", steps);
    if (problems.length) throw failed("the plan has a step the panel refuses: " + problems.join("; "));
    return [200, plan];
  }

  #findRoute(method: string, path: string): { fn?: RouteHandler; params: Record<string, string>; other: boolean } {
    let other = false;
    for (const r of this.#routes) {
      const params = matchRoute(r.decl.path, path);
      if (!params) continue;
      if (r.decl.method !== method.toUpperCase()) {
        other = true;
        continue;
      }
      return { fn: r.fn, params, other };
    }
    return { params: {}, other };
  }

  async #serve(req: IncomingMessage, res: ServerResponse): Promise<void> {
    const url = new URL(req.url ?? "/", "http://addon");
    const parts = url.pathname.replace(/^\/+|\/+$/g, "").split("/");
    const method = req.method ?? "GET";
    const state = { close: false };
    const body = async (): Promise<Buffer> => {
      try {
        return await readBody(req);
      } catch (e) {
        // What is left of the body can't be told from the next request.
        state.close = true;
        throw e;
      }
    };
    const call = async (): Promise<unknown> => {
      const raw = await body();
      try {
        return raw.length ? JSON.parse(raw.toString("utf8")) : {};
      } catch (e) {
        throw badCall(`The call isn't what the add-on protocol says: ${(e as Error).message}`);
      }
    };
    const send = (status: number, out: unknown) => answer(res, status, out, state.close);
    try {
      if (method === "GET" && url.pathname === "/health") {
        let status: "ok" | "degraded" = "ok";
        if (this.check) {
          try {
            await this.check();
          } catch (e) {
            this.log.warn(`the add-on can't take calls: ${e instanceof Error ? e.message : String(e)}`);
            status = "degraded";
          }
        }
        return send(200, { status, version: this.#manifest.version, apiVersion: apiVersions[0] });
      }
      if (method === "POST" && parts.length === 2 && parts[0] === "hooks") {
        // The panel hangs up once it stops waiting, past the hook's deadline.
        const gone = new AbortController();
        res.once("close", () => {
          if (!res.writableFinished) gone.abort();
        });
        return send(...(await this.#answerHook(decode(parts[1] ?? ""), await call(), gone.signal)));
      }
      if (method === "POST" && parts.length === 3 && parts[0] === "provide") {
        return send(...(await this.#answerProvide(decode(parts[1] ?? ""), decode(parts[2] ?? ""), await call())));
      }
      if (method === "POST" && parts.length === 3 && parts[0] === "kinds") {
        return send(...(await this.#answerKind(decode(parts[1] ?? ""), parts[2] ?? "", await call())));
      }
      const rest = "/" + parts.slice(1).join("/");
      if (parts[0] === "routes") {
        const found = this.#findRoute(method, rest);
        if (!found.fn && found.other) return send(405, problem(405, "addon.method_not_allowed", `The route doesn't take ${method}.`));
        if (!found.fn) return send(404, problem(404, "addon.not_found", `The add-on has no route ${rest}.`));
        return reply(res, await found.fn(request(req, url, rest, found.params, await body())), state.close);
      }
      if (method === "GET" && parts[0] === "ui") {
        if (!this.#screens) return send(404, problem(404, "addon.not_found", "The add-on has no screens."));
        return reply(res, await this.#screens(request(req, url, rest, {}, await body())), state.close);
      }
      return send(404, problem(404, "addon.not_found", `The add-on serves nothing at ${url.pathname}.`));
    } catch (e) {
      if (e instanceof AddonError) {
        const status = e.status >= 400 ? e.status : 500;
        this.log.warn(`answering ${method} ${url.pathname}: ${e.message}`);
        return send(status, problem(status, e.code || "addon.failed", e.message));
      }
      if (e instanceof Denied) return send(422, problem(422, "addon.denied", e.reason));
      this.log.error(`answering ${method} ${url.pathname}:`, e);
      return send(500, problem(500, "addon.failed", e instanceof Error ? e.message : String(e)));
    }
  }

  /** Returns an HTTP server that serves the add-on. */
  server(): Server {
    return createServer((req, res) => {
      this.#serve(req, res).catch((e: unknown) => {
        this.log.error("answering a request:", e);
        if (!res.headersSent) answer(res, 500, problem(500, "addon.failed", "The add-on couldn't answer."), true);
        else res.destroy();
      });
    });
  }

  /** Serves the add-on on the socket systemd passed, or the one path names. */
  async listen(path = ""): Promise<Server> {
    const server = this.server();
    if (process.env["LISTEN_FDS"] === "1" && process.env["LISTEN_PID"] === String(process.pid)) {
      await new Promise<void>((resolve) => server.listen({ fd: 3 }, resolve));
      return server;
    }
    if (!path) throw new Error("systemd passed no socket; name one with --socket");
    if (existsSync(path)) unlinkSync(path);
    await new Promise<void>((resolve, reject) => {
      server.once("error", reject);
      server.listen(path, () => {
        server.off("error", reject);
        resolve();
      });
    });
    return server;
  }

  /** The add-on program's main: with the argument manifest it prints its addon.yaml; otherwise it serves until it is told to stop. */
  async run(argv: string[] = process.argv.slice(2)): Promise<void> {
    let socket = "";
    const rest: string[] = [];
    for (let i = 0; i < argv.length; i++) {
      const a = argv[i] ?? "";
      if (a === "--socket" || a === "-socket") socket = argv[++i] ?? "";
      else if (a.startsWith("--socket=")) socket = a.slice("--socket=".length);
      else rest.push(a);
    }
    if (rest[0] === "manifest") {
      process.stdout.write(this.manifestYAML());
      return;
    }
    if (rest.length) throw new Error(`unknown command ${JSON.stringify(rest[0])}`);
    const problems = this.validateManifest();
    if (problems.length) throw new Error("the manifest can't be used:\n- " + problems.join("\n- "));
    if (!this.panel) {
      try {
        this.panel = connectPanel();
      } catch (e) {
        if (!(e instanceof NoPanelError)) throw e;
      }
    }
    const server = await this.listen(socket);
    await new Promise<void>((resolve) => {
      const stop = () => server.close(() => resolve());
      process.once("SIGTERM", stop);
      process.once("SIGINT", stop);
    });
    await this.wait();
  }
}

function decode(part: string): string {
  try {
    return decodeURIComponent(part);
  } catch {
    throw badCall(`The path part ${part} isn't escaped as URLs escape them.`);
  }
}

function answer(res: ServerResponse, status: number, out: unknown, close: boolean): void {
  const raw = Buffer.from(JSON.stringify(out ?? {}));
  write(res, status, raw, status >= 400 ? "application/problem+json" : "application/json", {}, close);
}

function reply(res: ServerResponse, out: unknown, close: boolean): void {
  if (out instanceof Reply) return write(res, out.status, out.body, out.contentType, out.headers, close);
  return answer(res, 200, out === undefined ? {} : out, close);
}

function write(res: ServerResponse, status: number, body: Buffer, contentType: string, extra: Readonly<Record<string, string>>, close: boolean): void {
  res.writeHead(status, { ...extra, "Content-Type": contentType, "Content-Length": body.length, ...(close ? { Connection: "close" } : {}) });
  res.end(body);
}

function request(req: IncomingMessage, url: URL, path: string, params: Record<string, string>, body: Buffer): AddonRequest {
  const header = (name: string) => {
    const v = req.headers[name];
    return typeof v === "string" ? v : "";
  };
  return {
    method: req.method ?? "GET", path, query: url.searchParams, params, headers: req.headers, body,
    actor: actorOf(header(headers.actor)),
    requestId: header(headers.requestId),
    frameBase: header(headers.frameBase),
    nonce: header(headers.nonce),
    json<T = JSONValue>(): T | undefined {
      if (!body.length) return undefined;
      try {
        return JSON.parse(body.toString("utf8")) as T;
      } catch (e) {
        throw new AddonError(`The request's body isn't JSON: ${(e as Error).message}`, 400, "addon.bad_request");
      }
    },
  };
}

/** Returns who asks for a route or a screen, from the header the panel sends, or undefined when it doesn't say. */
export function actorOf(raw: string): Actor | undefined {
  if (!raw) return undefined;
  try {
    const a: unknown = JSON.parse(raw);
    if (!isObject(a) || typeof a["type"] !== "string" || !a["type"]) return undefined;
    return a as unknown as Actor;
  } catch {
    return undefined;
  }
}

/**
 * Reads a request's body, sent whole with its length or in chunks, as the
 * panel passes on a body it can't tell the length of, refusing one longer
 * than limit.
 */
export function readBody(req: IncomingMessage, limit = maxCall): Promise<Buffer> {
  const tooLarge = () => new AddonError(`The request is larger than ${limit} bytes.`, 413, "addon.too_large");
  const length = Number(req.headers["content-length"] ?? 0);
  if (length > limit) return Promise.reject(tooLarge());
  return new Promise((resolve, reject) => {
    const chunks: Buffer[] = [];
    let size = 0;
    let done = false;
    const finish = (err?: AddonError) => {
      if (done) return;
      done = true;
      req.off("data", onData);
      if (err) reject(err);
      else resolve(Buffer.concat(chunks));
    };
    const onData = (chunk: Buffer) => {
      size += chunk.length;
      if (size > limit) return finish(tooLarge());
      chunks.push(chunk);
    };
    req.on("data", onData);
    req.on("end", () => finish());
    req.on("error", () => finish(badCall("The request's body couldn't be read.")));
    req.on("aborted", () => finish(badCall("The request ended before its body did.")));
  });
}

/** Returns a provider's settings, refusing settings it doesn't know, so a misspelt one is reported to the admin rather than ignored. */
export function decodeSettings<K extends string>(settings: JSONObject, known: readonly K[]): Partial<Record<K, JSONValue>> {
  const unknown = Object.keys(settings).filter((k) => !(known as readonly string[]).includes(k)).sort();
  if (unknown.length) throw invalid(`the settings have ${unknown.join(", ")}, which the add-on doesn't know`);
  const out: Partial<Record<K, JSONValue>> = {};
  for (const k of known) if (Object.hasOwn(settings, k)) out[k] = settings[k] as JSONValue;
  return out;
}
