import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useRef } from "react";
import { useSession } from "@/app/identity/session";
import type { ChangeOptions } from "@/app/screens/resources/api";
import { type Kind, type Resource, useKinds } from "@/app/screens/resources/kinds";
import {
  isMissing,
  type Notice,
  resourceStream,
  useResource,
  useResourceList,
} from "@/app/screens/resources/queries";
import { type ApiClient, type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import { useLiveEvents } from "@/lib/live";

/*
 * What the module's screens read from the panel besides the generic
 * operations of its kinds: the overview, restore points and the files in
 * them, the backups that ran, checks and restore tests, the backup key,
 * an account's own backups and archives, and the server's restore.
 */

export type DestinationSpec = Schemas["BackupsDestinationSpec"];
export type DestinationStatus = Schemas["BackupsDestinationStatus"];
export type PolicySpec = Schemas["BackupsPolicySpec"];
export type PolicyStatus = Schemas["BackupsPolicyStatus"];
export type RestoreSpec = Schemas["BackupsRestoreSpec"];
export type RestoreStatus = Schemas["BackupsRestoreStatus"];
export type ArchiveSpec = Schemas["BackupsArchiveSpec"];
export type ArchiveStatus = Schemas["BackupsArchiveStatus"];
export type Target = Schemas["BackupsTarget"];
export type Retention = Schemas["BackupsRetention"];
export type Overview = Schemas["BackupsOverview"];
export type Coverage = Schemas["BackupsCoverage"];
export type Point = Schemas["BackupsPointView"];
export type PointResource = Schemas["BackupsPointResource"];
export type FileEntry = Schemas["BackupsFileEntry"];
export type RunRecord = Schemas["BackupsRunRecord"];
export type RunSummary = Schemas["BackupsRunSummary"];
export type TestRecord = Schemas["BackupsTestRecord"];
export type TestSummary = Schemas["BackupsTestSummary"];
export type KeyState = Schemas["BackupsKeyState"];
export type Ceremony = Schemas["BackupsCeremony"];
export type HostKey = Schemas["BackupsHostKey"];
export type Provider = Schemas["BackupsProvider"];
export type ServerSource = Schemas["BackupsServerSource"];
export type ServerBackup = Schemas["BackupsServerBackup"];
export type ImportRequest = Schemas["BackupsImportRequest"];
export type ImportResult = Schemas["BackupsImportResult"];
export type Frequency = PolicySpec["frequency"];
export type DestinationType = DestinationSpec["type"];
export type PointSource = Point["source"];
export type Outcome = RunSummary["outcome"];

/** The module's kinds. */
export const kindNames = {
  destination: "backups.destination",
  policy: "backups.policy",
  schedule: "backups.schedule",
  restore: "backups.restore",
  archive: "backups.archive",
  replication: "backups.replication",
} as const;

/** Where the module's screens are. */
export const base = "/backups";

/** A resource with its spec and status read as its kind's schemas say. */
export interface Typed<Spec, State> {
  resource: Resource;
  id: string;
  spec: Spec;
  status: State | undefined;
}

function typed<Spec, State>(resource: Resource): Typed<Spec, State> {
  return {
    resource,
    id: resource.id,
    spec: resource.spec as Spec,
    status: (resource.status ?? undefined) as State | undefined,
  };
}

export type Destination = Typed<DestinationSpec, DestinationStatus>;
export type Policy = Typed<PolicySpec, PolicyStatus>;
export type RestoreJob = Typed<RestoreSpec, RestoreStatus>;
export type Archive = Typed<ArchiveSpec, ArchiveStatus>;

/** One of the panel's kinds by its name, once the kinds have loaded. */
export function useKind(name: string): {
  kind: Kind | undefined;
  pending: boolean;
  error: unknown;
} {
  const all = useKinds();
  return {
    kind: all.data?.find((k) => k.name === name),
    pending: all.isPending,
    error: all.error,
  };
}

/** Every resource of one of the module's kinds the person may see, kept current. */
function useTyped<Spec, State>(name: string, query: Record<string, string> = {}) {
  const { kind, pending, error } = useKind(name);
  const list = useResourceList(kind, query);
  const items = useMemo(
    () => (list.data?.items ?? []).filter((r) => !r.deletedAt).map((r) => typed<Spec, State>(r)),
    [list.data],
  );
  return {
    kind,
    items,
    pending: pending || (kind !== undefined && list.isPending),
    error: error ?? list.error,
    refetch: list.refetch,
  };
}

export const useDestinations = () =>
  useTyped<DestinationSpec, DestinationStatus>(kindNames.destination);
export const usePolicies = () => useTyped<PolicySpec, PolicyStatus>(kindNames.policy);
export const useRestores = () => useTyped<RestoreSpec, RestoreStatus>(kindNames.restore);
export const useArchives = () => useTyped<ArchiveSpec, ArchiveStatus>(kindNames.archive);

/** One resource of the module's kinds, kept current. */
export function useOne<Spec, State>(name: string, id: string | undefined) {
  const { kind, pending, error } = useKind(name);
  const one = useResource(kind, id);
  return {
    kind,
    item: one.data ? typed<Spec, State>(one.data) : undefined,
    pending: pending || (kind !== undefined && one.isPending),
    error: error ?? one.error,
    missing: isMissing(one.error),
    refetch: one.refetch,
  };
}

/** Whose backups a screen shows: the server's, or an account's. */
export interface Owner {
  level: "server" | "account";
  id?: string;
}

/** An owner as the API's owner parameter writes it. */
export function ownerParam(owner: Owner): string {
  return owner.level === "account" && owner.id ? `account:${owner.id}` : "server";
}

/** The person's own: their account when they belong to one, the server otherwise. */
export function useHomeOwner(): Owner {
  const { session } = useSession();
  const home = session?.user.home;
  return home?.level === "account" && home.id
    ? { level: "account", id: home.id }
    : { level: "server" };
}

export function useOverview(owner: Owner) {
  const api = useApi();
  return useQuery({
    queryKey: ["backups", "overview", ownerParam(owner)],
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/backups/overview", { params: { query: { owner: ownerParam(owner) } } }),
      ),
  });
}

/** What the time browser asks for. */
export interface PointQuery {
  owner: Owner;
  account?: string;
  resource?: string;
  source?: PointSource;
  destination?: string;
  before?: string;
  cursor?: string;
  limit?: number;
}

export function listPoints(api: ApiClient, q: PointQuery) {
  return unwrap(
    api.GET("/api/v1/backups/points", {
      params: {
        query: {
          owner: ownerParam(q.owner),
          ...(q.account ? { account: q.account } : {}),
          ...(q.resource ? { resource: q.resource } : {}),
          ...(q.source ? { source: q.source } : {}),
          ...(q.destination ? { destination: q.destination } : {}),
          ...(q.before ? { before: q.before } : {}),
          ...(q.cursor ? { cursor: q.cursor } : {}),
          ...(q.limit ? { limit: q.limit } : {}),
        },
      },
    }),
  );
}

export function usePoints(q: PointQuery, enabled = true) {
  const api = useApi();
  return useQuery({
    queryKey: ["backups", "points", q],
    queryFn: () => listPoints(api, q),
    enabled,
  });
}

export function usePoint(id: string | undefined) {
  const api = useApi();
  return useQuery({
    queryKey: ["backups", "point", id],
    queryFn: () =>
      unwrap(api.GET("/api/v1/backups/points/{point}", { params: { path: { point: id ?? "" } } })),
    enabled: !!id,
  });
}

/** What a restore point holds in a directory; its own directories without one. */
export function usePointFiles(point: string | undefined, dir: string | undefined) {
  const api = useApi();
  return useQuery({
    queryKey: ["backups", "files", point, dir ?? ""],
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/backups/points/{point}/files", {
          params: { path: { point: point ?? "" }, query: dir ? { dir } : {} },
        }),
      ),
    enabled: !!point,
    // Listing a backup's files asks its destination, which takes a moment.
    staleTime: 5 * 60_000,
  });
}

/** How long a burst of notices settles before the backups that ran load again. */
const settleMs = 250;

/**
 * Loads the backups that ran again when the panel says a policy changed:
 * its status does as one of its backups starts and as it ends.
 */
function useRunUpdates(policy: string | undefined) {
  const client = useQueryClient();
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);
  useEffect(
    () => () => {
      if (timer.current) {
        clearTimeout(timer.current);
      }
    },
    [],
  );
  const reload = () => {
    if (timer.current) {
      return;
    }
    timer.current = setTimeout(() => {
      timer.current = null;
      void client.invalidateQueries({ queryKey: ["backups", "runs"] });
    }, settleMs);
  };
  useLiveEvents<Notice>(
    resourceStream,
    ["notice"],
    (event) => {
      if (event.data.kind === kindNames.policy && (!policy || event.data.id === policy)) {
        reload();
      }
    },
    reload,
  );
}

/** The backups that ran, of one policy or of every one, newest first and kept current. */
export function useRuns(policy?: string, limit = 20) {
  const api = useApi();
  useRunUpdates(policy);
  return useQuery({
    queryKey: ["backups", "runs", policy ?? "", limit],
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/backups/runs", {
          params: { query: { ...(policy ? { policy } : {}), limit } },
        }),
      ),
  });
}

export function useTests(destination?: string, limit = 50) {
  const api = useApi();
  return useQuery({
    queryKey: ["backups", "tests", destination ?? "", limit],
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/backups/tests", {
          params: { query: { ...(destination ? { destination } : {}), limit } },
        }),
      ),
  });
}

/** The destinations modules and add-ons provide, for people to choose from. */
export function useProviders(enabled = true) {
  const api = useApi();
  return useQuery({
    queryKey: ["backups", "providers"],
    queryFn: () => unwrap(api.GET("/api/v1/backups/providers")),
    enabled,
  });
}

export function useKeyState(enabled = true) {
  const api = useApi();
  return useQuery({
    queryKey: ["backups", "key"],
    queryFn: () => unwrap(api.GET("/api/v1/backups/key")),
    enabled,
  });
}

export function beginCeremony(api: ApiClient) {
  return unwrap(api.POST("/api/v1/backups/key/ceremony"));
}

/** Keeps the key a ceremony showed, once it is typed back: a dry run checks what was typed. */
export async function confirmCeremony(
  api: ApiClient,
  ceremony: string,
  key: string,
  options: ChangeOptions,
): Promise<ChangeSet> {
  return (await unwrap(
    api.POST("/api/v1/backups/key/ceremony/{ceremony}/confirm", {
      params: {
        path: { ceremony },
        query: options.dryRun ? { dryRun: true } : {},
        ...(options.idempotencyKey
          ? { header: { "Idempotency-Key": options.idempotencyKey } }
          : {}),
      },
      body: { key },
    }),
  )) as ChangeSet;
}

export function scanHostKeys(api: ApiClient, host: string, port?: number) {
  return unwrap(
    api.GET("/api/v1/backups/hostkeys", {
      params: { query: { host, ...(port ? { port } : {}) } },
    }),
  );
}

export function backUpAccount(api: ApiClient, account: string) {
  return unwrap(
    api.POST("/api/v1/backups/accounts/{account}/backup", {
      params: { path: { account } },
    }),
  );
}

export async function restoreAccount(
  api: ApiClient,
  account: string,
  point: string,
  options: ChangeOptions,
): Promise<ChangeSet> {
  return (await unwrap(
    api.POST("/api/v1/backups/accounts/{account}/restore", {
      params: {
        path: { account },
        query: options.dryRun ? { dryRun: true } : {},
        ...(options.idempotencyKey
          ? { header: { "Idempotency-Key": options.idempotencyKey } }
          : {}),
      },
      body: { point },
    }),
  )) as ChangeSet;
}

/** Imports an archive on the server into an account: a dry run previews what it makes. */
export async function importArchive(
  api: ApiClient,
  account: string,
  body: ImportRequest,
  options: ChangeOptions,
): Promise<ImportResult> {
  return unwrap(
    api.POST("/api/v1/backups/imports", {
      params: {
        query: { owner: `account:${account}`, ...(options.dryRun ? { dryRun: true } : {}) },
        ...(options.idempotencyKey
          ? { header: { "Idempotency-Key": options.idempotencyKey } }
          : {}),
      },
      body,
    }),
  );
}

/** Where an archive is downloaded from, by the panel's own cookie. */
export function archiveDownload(id: string): string {
  return `/api/v1/backups/archives/${encodeURIComponent(id)}/download`;
}

export function listServerBackups(api: ApiClient, source: ServerSource) {
  return unwrap(api.POST("/api/v1/backups/server/backups", { body: source }));
}

export function restoreServer(
  api: ApiClient,
  source: ServerSource,
  snapshot: string,
  dryRun: boolean,
) {
  return unwrap(
    api.POST("/api/v1/backups/server/restore", {
      params: { query: dryRun ? { dryRun: true } : {} },
      body: { source, snapshot },
    }),
  );
}

export function useStandbys(enabled = true) {
  const api = useApi();
  return useQuery({
    queryKey: ["backups", "standbys"],
    queryFn: () => unwrap(api.GET("/api/v1/backups/standbys")),
    enabled,
  });
}

/** A list the panel may answer with as null when it's empty, as a list. */
export function list<T>(items: readonly T[] | null | undefined): T[] {
  return items ? [...items] : [];
}
