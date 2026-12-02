/**
 * The TypeScript SDK for Racksail add-ons, on Node.js.
 *
 * An add-on runs as its own sandboxed systemd service and talks to the panel
 * over a Unix socket: the panel calls the add-on's hooks, the capabilities
 * it provides, the plans and applies of the kinds it adds, and its routes
 * and screens; the add-on calls the panel's API with a token limited to the
 * permissions it was granted. The protocol is spec/addon-protocol.json in
 * the Racksail repository.
 *
 * An add-on starts from its manifest and registers what it answers, and
 * each registration adds itself to the manifest with the hook level it
 * needs. "@racksail/addon-sdk/testing" fakes the panel for its tests.
 */
import { apiVersions as versions } from "./manifest.ts";

/** The hook API versions this SDK speaks, newest first. */
export const apiVersions = versions;

/** A hook API version this SDK speaks. */
export type ApiVersion = (typeof apiVersions)[number];

/** Reports whether the SDK speaks a hook API version. */
export function supports(version: string): version is ApiVersion {
  return (apiVersions as readonly string[]).includes(version);
}

export {
  Addon, AddonError, Denied, HookCall, Reply, actorOf, decodeSettings, deny, failed, invalid, matchRoute, maxCall, mfaFailed,
  mfaPassed, mfaPending, readBody, refuse, signIn,
} from "./addon.ts";
export type {
  AddonRequest, AIChatAnswer, AIChatRequest, AIMessage, AIProvider, AITool, AIToolCall, AIUsage, BillingAccount, BillingNotice,
  BillingPeriod, BillingSystem, BillingUsage, DNSProvider, DNSRecord, DNSRecordSet, FailoverAddress, FailoverIPs, HookOptions,
  Identity, Logger, Message, Method, MFAChallenge, MFAResult, MFAUser, NewChange, NotificationEvent, Notifier, PasswordSignIn,
  RedirectSignIn, RouteHandler, SecondStep, SignIn, SignInProvider, SignInStart,
} from "./addon.ts";
export { capabilities, levels, matchPoint, overlap, validateManifest } from "./manifest.ts";
export type {
  ActionDecl, Capability, DataScope, HookDecl, KindDecl, Limits, Manifest, ManifestInput, Permissions, RouteDecl, UIEntry,
} from "./manifest.ts";
export { APIError, NoPanelError, Panel, connectPanel, envPanelSocket } from "./panel.ts";
export type { ChangeOptions, ListOptions, NewResource, Resource, ResourceList, Update } from "./panel.ts";
export { headers, isObject, problem } from "./protocol.ts";
export type {
  Actor, ChangeSet, ConfigPatch, Conflict, Contribution, Effect, Estimate, FieldDiff, FieldProblem, Health, HealthCheck,
  HookBody, HookLevel, HookReply, JSONObject, JSONValue, KindAction, KindApplied, KindCall, KindPlan, KindResource, Op,
  Problem, ResourceChange, Risk, Scope, Snapshot, Source, Step, StepOutcome, StepResult,
} from "./protocol.ts";
export { checkSteps, cleanPath, ensureDir, kindOps, listDir, readFile, removePath, statPath, writeFile } from "./kinds.ts";
export { dumpYAML } from "./yaml.ts";
