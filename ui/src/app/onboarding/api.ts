import { type ApiClient, type Schemas, unwrap } from "@/lib/api/client";

export type Wizard = Schemas["SetupWizard"];
export type StepId = Schemas["SetupStep"]["id"];
export type StepState = Schemas["SetupStep"]["state"];
export type Checks = Schemas["SetupChecks"];
export type CheckInput = Schemas["SetupCheckInput"];
export type NameCheck = Schemas["SetupNameCheck"];
export type Port = Schemas["SetupPort"];

/** The wizard's steps in the order it shows them, as the panel keeps them. */
export const stepIds: readonly StepId[] = [
  "profile",
  "name",
  "network",
  "assistant",
  "backups",
  "notifications",
  "start",
];

/** Who may see the wizard and run its checks, and who may save its progress. */
export const setupReadPermission = "core.setup.read";
export const setupManagePermission = "core.setup.manage";

export const wizardKey = ["setup", "wizard"] as const;

export function getWizard(api: ApiClient): Promise<Wizard> {
  return unwrap(api.GET("/api/v1/setup"));
}

/** Marks steps and finishes the wizard, or offers it again. */
export function saveWizard(
  api: ApiClient,
  change: { steps?: { id: StepId; state: StepState }[]; finished?: boolean },
): Promise<Wizard> {
  return unwrap(api.PUT("/api/v1/setup", { body: change }));
}

export function runChecks(api: ApiClient, input: CheckInput): Promise<Checks> {
  return unwrap(api.POST("/api/v1/setup/checks", { body: input }));
}

/** The state of a step, todo when the panel doesn't list it. */
export function stateOf(wizard: Wizard | undefined, id: StepId): StepState {
  return wizard?.steps?.find((s) => s.id === id)?.state ?? "todo";
}

/** The first step still to do, or the last one when every step is done or skipped. */
export function nextStep(wizard: Wizard | undefined): StepId {
  return stepIds.find((id) => stateOf(wizard, id) === "todo") ?? "start";
}

/** Splits a fully qualified name into the host name and its domain. */
export function splitName(fqdn: string): { hostname: string; domain: string } {
  const name = fqdn.trim().toLowerCase().replace(/\.$/, "");
  const dot = name.indexOf(".");
  return dot < 0
    ? { hostname: name, domain: "" }
    : { hostname: name.slice(0, dot), domain: name.slice(dot + 1) };
}

/**
 * The model the wizard suggests: of the models the server's memory can run,
 * the largest that needs at most half of it, leaving the rest for what the
 * server hosts; the smallest when none is that small.
 */
export function suggestModel<T extends { requires?: { memoryMB?: number } }>(
  models: readonly T[],
  memoryBytes: number | undefined,
): T | undefined {
  if (!memoryBytes) {
    return undefined;
  }
  const memoryMB = memoryBytes / (1 << 20);
  const need = (m: T) => m.requires?.memoryMB ?? 0;
  const fits = models.filter((m) => need(m) <= memoryMB);
  const easy = fits.filter((m) => need(m) <= memoryMB / 2);
  const pool = easy.length > 0 ? easy : fits;
  return [...pool].sort((a, b) => (easy.length > 0 ? need(b) - need(a) : need(a) - need(b)))[0];
}
