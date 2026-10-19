import { useQuery } from "@tanstack/react-query";
import type { ChangeOptions } from "@/app/screens/resources/api";
import { type Kind, type Resource, useKinds } from "@/app/screens/resources/kinds";
import { type ApiClient, type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import { kindNames } from "./links";

export type EngineInfo = Schemas["DatabasesEngineInfo"];
export type ServerSpec = Schemas["DatabasesServerSpec"];
export type ServerStatus = Schemas["DatabasesServerStatus"];
export type DatabaseSpec = Schemas["DatabasesDatabaseSpec"];
export type DatabaseStatus = Schemas["DatabasesDatabaseStatus"];
export type UserSpec = Schemas["DatabasesUserSpec"];
export type UserStatus = Schemas["DatabasesUserStatus"];
export type AdminerStatus = Schemas["DatabasesAdminerStatus"];
export type SlowQueryDigest = Schemas["DatabasesSlowQueryDigest"];
export type Compatibility = Schemas["DatabasesCompatibility"];
export type SwitchEngine = Schemas["DatabasesSwitchEngineInput"]["engine"];
export type CloneBody = Schemas["CloneInputBody"];

export { type AdminerLink, kindNames, openInAdminer, ownerLabel, paths } from "./links";

/** The engines that keep databases and users, rather than cache keys. */
export const sqlEngines: readonly string[] = ["mariadb", "mysql", "percona", "postgresql"];

/** Whether an engine keeps databases and users. */
export function isSQL(engine: string | undefined): boolean {
  return engine !== undefined && sqlEngines.includes(engine);
}

/** A server's settings and what Racksail last saw of it. */
export function serverOf(resource: Pick<Resource, "spec" | "status">): {
  spec: ServerSpec;
  status: ServerStatus;
} {
  return {
    spec: (resource.spec ?? {}) as ServerSpec,
    status: (resource.status ?? {}) as ServerStatus,
  };
}

/** A database's settings and what Racksail last saw of it. */
export function databaseOf(resource: Pick<Resource, "spec" | "status">): {
  spec: DatabaseSpec;
  status: DatabaseStatus;
} {
  return {
    spec: (resource.spec ?? {}) as DatabaseSpec,
    status: (resource.status ?? {}) as DatabaseStatus,
  };
}

/** A user's settings and what Racksail last saw of it. */
export function userOf(resource: Pick<Resource, "spec" | "status">): {
  spec: UserSpec;
  status: UserStatus;
} {
  return {
    spec: (resource.spec ?? {}) as UserSpec,
    status: (resource.status ?? {}) as UserStatus,
  };
}

/** The module's kinds as the panel describes them, once they have loaded. */
export function useDatabaseKinds(): {
  server?: Kind;
  database?: Kind;
  user?: Kind;
  adminer?: Kind;
  isPending: boolean;
  isError: boolean;
  error: unknown;
  refetch: () => void;
} {
  const kinds = useKinds();
  const find = (name: string) => kinds.data?.find((k) => k.name === name);
  const server = find(kindNames.server);
  const database = find(kindNames.database);
  const user = find(kindNames.user);
  const adminer = find(kindNames.adminer);
  return {
    ...(server ? { server } : {}),
    ...(database ? { database } : {}),
    ...(user ? { user } : {}),
    ...(adminer ? { adminer } : {}),
    isPending: kinds.isPending,
    isError: kinds.isError,
    error: kinds.error,
    refetch: () => void kinds.refetch(),
  };
}

/** The engines and versions servers can run, for who may see servers. */
export function useEngines(enabled = true) {
  const api = useApi();
  return useQuery({
    queryKey: ["databases", "engines"],
    queryFn: async () => (await unwrap(api.GET("/api/v1/databases/engines"))).engines ?? [],
    staleTime: 60_000,
    enabled,
  });
}

/** What stands in the way of a server switching to an engine and version. */
export function useCompatibility(
  server: string,
  target: { engine: SwitchEngine; version: string } | undefined,
) {
  const api = useApi();
  return useQuery({
    queryKey: ["databases", "compatibility", server, target?.engine, target?.version],
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/databases/servers/{id}/compatibility", {
          params: {
            path: { id: server },
            query: { engine: target?.engine ?? "mariadb", version: target?.version ?? "" },
          },
        }),
      ),
    enabled: target !== undefined,
  });
}

/** The query and header that make a change a dry run, or apply it once. */
function changeParams(options: ChangeOptions) {
  return {
    ...(options.dryRun ? { query: { dryRun: true } } : {}),
    ...(options.idempotencyKey ? { header: { "Idempotency-Key": options.idempotencyKey } } : {}),
  };
}

/** Gives a user a new password: the one given, or a strong one the panel makes. */
export async function rotatePassword(
  api: ApiClient,
  id: string,
  password: string | undefined,
  options: ChangeOptions = {},
): Promise<ChangeSet> {
  return (await unwrap(
    api.POST("/api/v1/databases/users/{id}/rotate-password", {
      params: { path: { id }, ...changeParams(options) },
      body: password ? { password } : {},
    }),
  )) as unknown as ChangeSet;
}

/** Copies a database, onto its own server or another of the same family. */
export async function cloneDatabase(
  api: ApiClient,
  id: string,
  body: CloneBody,
  options: ChangeOptions = {},
): Promise<ChangeSet> {
  return (await unwrap(
    api.POST("/api/v1/databases/databases/{id}/clone", {
      params: { path: { id }, ...changeParams(options) },
      body,
    }),
  )) as unknown as ChangeSet;
}

/** The family an engine's clients speak, which decides where a server can switch. */
export function familyOf(
  engines: readonly EngineInfo[],
  engine: string,
): EngineInfo["family"] | "" {
  return engines.find((e) => e.id === engine)?.family ?? "";
}

/** Orders versions such as 8.4 and 11.8. */
function versionNumber(version: string): number {
  const [major = "0", minor = "0"] = version.split(".");
  return Number(major) * 1000 + Number(minor);
}

/**
 * Where a server can switch to: another engine of the MySQL family at any
 * of its versions, or a newer version of PostgreSQL. Caches don't switch.
 */
export function switchTargets(
  engines: readonly EngineInfo[],
  engine: string,
  version: string,
): { engine: SwitchEngine; version: string }[] {
  const family = familyOf(engines, engine);
  const out: { engine: SwitchEngine; version: string }[] = [];
  for (const e of engines) {
    if (e.family !== family || family === "keyvalue" || !isSQL(e.id)) {
      continue;
    }
    for (const v of e.versions ?? []) {
      const same = e.id === engine && v.version === version;
      const older = family === "postgresql" && versionNumber(v.version) <= versionNumber(version);
      const downgrade =
        family === "mysql" && e.id === engine && versionNumber(v.version) < versionNumber(version);
      if (!same && !older && !downgrade) {
        out.push({ engine: e.id as SwitchEngine, version: v.version });
      }
    }
  }
  return out;
}
