import { useMemo } from "react";
import { type Kind, type Resource, useKinds } from "@/app/screens/resources/kinds";
import { useResource, useResourceList } from "@/app/screens/resources/queries";
import { type ApiClient, type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { useLiveQuery } from "@/lib/live";

export type Server = Schemas["ClusterServer"];
export type ServerSpec = Schemas["ClusterServerSpec"];
export type ServerStatus = Schemas["ClusterServerStatus"];
export type Ranked = Schemas["ClusterRanked"];
export type Ranking = Schemas["ClusterPlacementRanking"];
/** What runs on the panel's own server alone, which what is placed on another server goes without. */
export type PanelOnly = NonNullable<Ranking["panelOnly"]>[number];
export type HubInfo = Schemas["ClusterHubInfo"];
export type JoinTicket = Schemas["ClusterJoinTicket"];
export type AddServerBody = Schemas["ClusterAddServerBody"];
export type Placement = Schemas["ClusterPlacement"];
export type Refusal = Schemas["ClusterRefusal"];
export type HubProblem = Schemas["ClusterHubProblem"];
export type Move = Schemas["ClusterMove"];
export type MoveStatus = Schemas["ClusterMoveStatus"];
export type Standby = Schemas["ClusterStandby"];
export type StandbyStatus = Schemas["ClusterStandbyStatus"];
/** How the replica of one of a pair's database servers stands. */
export type DatabaseReplica = Schemas["DatabaseReplica"];
export type PanelStandby = Schemas["ClusterPanelStandby"];

/** The kinds of the module, as the panel describes them. */
export const serverKind = "cluster.server";
export const placementKind = "cluster.placement";
export const moveKind = "cluster.move";
export const standbyKind = "cluster.standby";
export const panelStandbyKind = "cluster.panel_standby";

/** Where the panel streams the hub and where the next account goes. */
export const streamURL = "/api/v1/cluster/stream";

/** The roles a server can have, in the order the screens show them. */
export const roles = ["web", "database", "dns", "storage", "vms"] as const;
export type Role = (typeof roles)[number];

/** A kind of the module, once the panel has described it. */
export function useClusterKind(name: string): Kind | undefined {
  const kinds = useKinds();
  return useMemo(() => kinds.data?.find((k) => k.name === name), [kinds.data, name]);
}

/** The cluster's servers, kept current. */
export function useServers() {
  const kind = useClusterKind(serverKind);
  const list = useResourceList(kind);
  return { kind, ...list, servers: (list.data?.items ?? []) as unknown as Server[] };
}

/** One server, kept current. */
export function useServer(id: string) {
  const kind = useClusterKind(serverKind);
  const one = useResource(kind, id);
  return { kind, ...one, server: one.data as unknown as Server | undefined };
}

/** The placement settings, when they were saved. */
export function usePlacement() {
  const kind = useClusterKind(placementKind);
  const list = useResourceList(kind);
  const [first] = (list.data?.items ?? []) as unknown as Placement[];
  return { kind, ...list, placement: first };
}

/** The account moves, kept current. */
export function useMoves() {
  const kind = useClusterKind(moveKind);
  const list = useResourceList(kind);
  return { kind, ...list, moves: (list.data?.items ?? []) as unknown as Move[] };
}

/** The standby pairs, kept current. */
export function useStandbys() {
  const kind = useClusterKind(standbyKind);
  const list = useResourceList(kind);
  return { kind, ...list, pairs: (list.data?.items ?? []) as unknown as Standby[] };
}

/** The standby panel, when one is set up. */
export function usePanelStandby() {
  const kind = useClusterKind(panelStandbyKind);
  const list = useResourceList(kind);
  const [first] = (list.data?.items ?? []) as unknown as PanelStandby[];
  return { kind, ...list, standby: first };
}

/** A resource of the module as the generic screens see it. */
export function asResource(server: Server | Placement | Move | Standby | PanelStandby): Resource {
  return server as unknown as Resource;
}

/** A server's name by its ID, the panel's own for none. */
export function serverName(
  servers: readonly Server[],
  id: string | undefined,
  panel: string,
): string {
  if (!id) {
    return panel;
  }
  return servers.find((s) => s.id === id)?.spec.name ?? id;
}

const keys = {
  ranking: (role: string) => ["resources", "cluster", "ranking", role] as const,
  hub: () => ["resources", "cluster", "hub"] as const,
};

/**
 * Where the next account, or resource needing role, goes, and why not
 * elsewhere. The stream carries the ranking for accounts; another role's is
 * read again whenever that one changes. Nothing is read while it isn't
 * enabled.
 */
export function useRanking(role: Role = "web", enabled = true) {
  const api = useApi();
  return useLiveQuery<Ranking, Ranking>({
    queryKey: keys.ranking(role),
    queryFn: () =>
      unwrap(api.GET("/api/v1/cluster/placement/ranking", { params: { query: { role } } })),
    stream: { url: streamURL, types: ["ranking"] },
    apply: (_current, event) => (role === "web" ? event.data : undefined),
    enabled,
  });
}

/** The hub the servers' agents join and connect to, kept current by the stream. */
export function useHub() {
  const api = useApi();
  return useLiveQuery<HubInfo, HubInfo>({
    queryKey: keys.hub(),
    queryFn: () => unwrap(api.GET("/api/v1/cluster/hub")),
    stream: { url: streamURL, types: ["hub"] },
    apply: (_current, event) => event.data,
  });
}

/**
 * Adds a server with a join token: as a dry run for its preview, which
 * makes no token, or applied, when the answer holds the token once. The
 * token is kept nowhere, so it is shown only from that answer.
 */
export function addServer(
  api: ApiClient,
  body: AddServerBody,
  dryRun: boolean,
): Promise<JoinTicket> {
  return unwrap(
    api.POST("/api/v1/cluster/servers/add", {
      body,
      ...(dryRun ? { params: { query: { dryRun: true } } } : {}),
    }),
  );
}

/** Gives a server that hasn't joined yet a new join token, previewed first and shown once. */
export function newToken(
  api: ApiClient,
  id: string,
  hours: number,
  dryRun: boolean,
): Promise<JoinTicket> {
  return unwrap(
    api.POST("/api/v1/cluster/servers/{id}/token", {
      params: { path: { id }, ...(dryRun ? { query: { dryRun: true } } : {}) },
      body: hours > 0 ? { hours } : {},
    }),
  );
}

/** The share of a total still free, from 0 to 1, or undefined when unknown. */
export function share(free: number | undefined, total: number | undefined): number | undefined {
  if (!total || total <= 0 || free === undefined) {
    return undefined;
  }
  return Math.max(0, Math.min(1, free / total));
}

/** Whether a server runs the panel's own release; false while either isn't known. */
export function sameRelease(server: string | undefined, panel: string | undefined): boolean {
  if (!server || !panel) {
    return !panel;
  }
  return server.replace(/^v/, "") === panel.replace(/^v/, "");
}
