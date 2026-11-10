import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { useMemo } from "react";
import { type Kind, type Resource, useKinds } from "@/app/screens/resources/kinds";
import { useResource, useResourceList } from "@/app/screens/resources/queries";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";

export type Server = Schemas["ClusterServer"];
export type ServerSpec = Schemas["ClusterServerSpec"];
export type ServerStatus = Schemas["ClusterServerStatus"];
export type Ranked = Schemas["ClusterRanked"];
export type Ranking = Schemas["ClusterPlacementRanking"];
export type HubInfo = Schemas["ClusterHubInfo"];
export type JoinTicket = Schemas["ClusterJoinTicket"];
export type AddServerBody = Schemas["ClusterAddServerBody"];
export type Placement = Schemas["ClusterPlacement"];

/** The kinds of the module, as the panel describes them. */
export const serverKind = "cluster.server";
export const placementKind = "cluster.placement";

/** The roles a server can have, in the order the screens show them. */
export const roles = ["web", "database", "mail", "dns", "storage", "vms", "backups"] as const;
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

/** A server as the generic screens see it. */
export function asResource(server: Server | Placement): Resource {
  return server as unknown as Resource;
}

const keys = {
  ranking: (role: string) => ["resources", "cluster", "ranking", role] as const,
  hub: () => ["resources", "cluster", "hub"] as const,
};

/** Where the next account, or resource needing role, goes, and why not elsewhere. */
export function useRanking(role: Role = "web") {
  const api = useApi();
  return useQuery({
    queryKey: keys.ranking(role),
    queryFn: () =>
      unwrap(api.GET("/api/v1/cluster/placement/ranking", { params: { query: { role } } })),
    refetchInterval: 30_000,
  });
}

/** The hub the servers' agents join and connect to. */
export function useHub() {
  const api = useApi();
  return useQuery({
    queryKey: keys.hub(),
    queryFn: () => unwrap(api.GET("/api/v1/cluster/hub")),
    refetchInterval: 15_000,
  });
}

/**
 * Adds a server with a join token. The answer holds the token once; it is
 * kept nowhere, so it isn't retried and is shown only from the answer.
 */
export function useAddServer() {
  const api = useApi();
  const client = useQueryClient();
  return useMutation({
    mutationFn: (body: AddServerBody) => unwrap(api.POST("/api/v1/cluster/servers/add", { body })),
    onSettled: () => void client.invalidateQueries({ queryKey: ["resources"] }),
  });
}

/** Gives a server that hasn't joined yet a new join token, shown once. */
export function useNewToken(id: string) {
  const api = useApi();
  const client = useQueryClient();
  return useMutation({
    mutationFn: (hours: number) =>
      unwrap(
        api.POST("/api/v1/cluster/servers/{id}/token", {
          params: { path: { id } },
          body: hours > 0 ? { hours } : {},
        }),
      ),
    onSettled: () => void client.invalidateQueries({ queryKey: ["resources"] }),
  });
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
