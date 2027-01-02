import { useQuery } from "@tanstack/react-query";
import type { ChangeOptions } from "@/app/screens/resources/api";
import { type Kind, type Resource, useKinds } from "@/app/screens/resources/kinds";
import { type ApiClient, type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";

/*
 * What the migration screens read and send besides the kind's generic
 * operations: the kinds of servers migrations import from, a server's
 * host keys to confirm, and the import of a migration's accounts, which
 * is a change set of its own.
 */

export type MigrationSpec = Schemas["MigrationSpec"];
export type MigrationStatus = Schemas["MigrationStatus"];
export type Plan = Schemas["MigrationPlan"];
export type Warning = Schemas["MigrationWarning"];
export type SourceInfo = Schemas["MigrationSourceInfo"];
export type MigrationSettings = Schemas["MigrationSettings"];
export type SourceField = Schemas["MigrationField"];
export type Reach = SourceInfo["reach"];
export type HostKey = Schemas["MigrationHostKey"];
export type Transfer = Schemas["MigrationTransferState"];
export type Mapping = Schemas["MigrationMapping"];
export type Discovery = Schemas["MigrationDiscovery"];
export type Selection = Schemas["MigrationSelection"];
export type AccountChoice = Schemas["MigrationAccountChoice"];
export type ImportRecord = Schemas["MigrationImportRecord"];
export type ItemNote = Schemas["ItemNote"];
export type SiteMapping = Schemas["MigrationSiteMapping"];
export type DNSRecord = Schemas["DNSRecord"];

export const migrationKind = "migration.migration";

/** A migration as the panel answers with it, its spec and status typed. */
export type Migration = Resource & { spec: MigrationSpec; status?: MigrationStatus | null };

export const asMigration = (r: Resource) => r as Migration;

/** A list the panel may answer with as null when it's empty, as a list. */
export function list<T>(items: readonly T[] | null | undefined): T[] {
  return items ? [...items] : [];
}

/** The migration kind, once the panel has described it. */
export function useMigrationKind(): {
  kind: Kind | undefined;
  pending: boolean;
  error: unknown;
  refetch: () => void;
} {
  const kinds = useKinds();
  return {
    kind: kinds.data?.find((k) => k.name === migrationKind),
    pending: kinds.isPending,
    error: kinds.error,
    refetch: () => void kinds.refetch(),
  };
}

/** The kinds of servers migrations import from. */
export function useSources() {
  const api = useApi();
  return useQuery({
    queryKey: ["migration", "sources"],
    queryFn: () => unwrap(api.GET("/api/v1/migration/sources")),
    staleTime: 60_000,
  });
}

/** Asks a server for its SSH host keys, for the person to confirm one. */
export function lookUpHostKeys(api: ApiClient, host: string, port: number) {
  return unwrap(
    api.POST("/api/v1/migration/host-keys", { body: { host, ...(port > 0 ? { port } : {}) } }),
  );
}

/** Imports a migration's chosen accounts that aren't imported yet, as one change set. */
export async function importAccounts(
  api: ApiClient,
  id: string,
  options: ChangeOptions = {},
): Promise<ChangeSet> {
  return (await unwrap(
    api.POST("/api/v1/migration/migrations/{id}/import", {
      params: {
        path: { id },
        query: options.dryRun ? { dryRun: true } : {},
        header: options.idempotencyKey ? { "Idempotency-Key": options.idempotencyKey } : {},
      },
      body: {},
    }),
  )) as unknown as ChangeSet;
}

/** The ways a source is reached, its default first. */
export function reachesOf(s: SourceInfo | undefined): Reach[] {
  const declared = list(s?.reaches) as Reach[];
  return declared.length > 0 ? declared : s ? [s.reach] : [];
}

function hostOf(url: string | undefined): string | undefined {
  if (!url) {
    return undefined;
  }
  try {
    return new URL(url).host || undefined;
  } catch {
    return undefined;
  }
}

/**
 * What a migration reads, in a word: the server it reaches, the archive it
 * reads, the host it fetches from or asks, or the directory mounted here.
 */
export function whereFrom(spec: Pick<MigrationSpec, "settings" | "source">): string {
  const s = spec.settings;
  return (
    s.ssh?.host ||
    s.upload?.name ||
    hostOf(s.download?.url) ||
    hostOf(s.api?.url) ||
    s.mounted?.path ||
    spec.source
  );
}

/** Where a migration's screen is. */
export function migrationPath(id: string): string {
  return `/migration/${encodeURIComponent(id)}`;
}

export type Stage = NonNullable<MigrationStatus["stage"]>;

/** What comes next for a migration, the one primary thing its screen offers. */
export type Next =
  | "scan"
  | "map"
  | "sync"
  | "import"
  | "retry"
  | "prepare"
  | "cutover"
  | "finish"
  // Nothing: it's finished, or its plan says what is in the way.
  | null;

/** Whether a migration reads a server people map by hand. */
export function isMapped(m: Migration, sources: readonly SourceInfo[] | null | undefined): boolean {
  return sources?.find((s) => s.name === m.spec.source)?.mapping === true;
}

/**
 * Whether a migration brings accounts, whose domains move to this server
 * in the end. A home server's own shares, apps and virtual machines have
 * none, so there is nothing to preview or to switch.
 */
export function bringsAccounts(m: Migration, mapped: boolean): boolean {
  const st = m.status;
  return (
    mapped || !st?.inventory || list(st.inventory.accounts).length > 0 || st.cutover !== undefined
  );
}

/** The import that stopped part way, which is tried again or rolled back. */
export function failedImport(st: MigrationStatus | null | undefined): ImportRecord | undefined {
  return list(st?.imports).find((r) => r.state === "failed");
}

/** The imports that brought something over, all or part of it: those not rolled back. */
function broughtOver(st: MigrationStatus | null | undefined) {
  return list(st?.imports).filter((r) => r.state !== "rolled_back");
}

/** Whether accounts of the plan are waiting to be imported. */
export function accountsWaiting(st: MigrationStatus | null | undefined): boolean {
  const done = new Set(broughtOver(st).flatMap((r) => Object.keys(r.accounts ?? {})));
  return list(st?.plan?.accounts).some((a) => !a.skip && !done.has(a.source));
}

/**
 * Whether accounts, or the source's own items such as a home server's
 * shares and virtual machines, are waiting to be imported.
 */
export function importable(st: MigrationStatus | null | undefined): boolean {
  const brought = new Set(broughtOver(st).flatMap((r) => list(r.serverItems)));
  return accountsWaiting(st) || list(st?.plan?.server).some((key) => !brought.has(key));
}

/** What comes next, from where the migration is. */
export function nextStep(m: Migration, mapped: boolean): Next {
  const st = m.status;
  const stage: Stage = st?.stage ?? "new";
  if (stage === "finished") {
    return null;
  }
  if (stage === "new" || !st?.inventory) {
    return "scan";
  }
  if (failedImport(st)) {
    return "retry";
  }
  if (mapped && list(st.inventory.accounts).length === 0) {
    return "map";
  }
  if (stage === "scanned" || stage === "rolled_back") {
    return st.plan?.blocked ? null : "sync";
  }
  if (stage === "synced") {
    return importable(st) ? "import" : "sync";
  }
  if (stage === "imported") {
    if (importable(st)) {
      return "import";
    }
    if (!bringsAccounts(m, mapped)) {
      return "finish";
    }
    return st.cutover?.preparedAt ? "cutover" : "prepare";
  }
  return "finish";
}

/** The permission one of a migration's actions takes. */
export function actionPermission(action: string): string {
  return `${migrationKind}.${action}`;
}

/** The permission an import takes, besides those of what it makes. */
export const importPermission = `${migrationKind}.update`;

/** The actions behind each next step. */
export const nextAction: Record<Exclude<Next, null | "map" | "import" | "retry">, string> = {
  scan: "scan",
  sync: "sync",
  prepare: "prepare_cutover",
  cutover: "cutover",
  finish: "finish",
};
