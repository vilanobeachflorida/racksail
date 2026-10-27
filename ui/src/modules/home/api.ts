import { useQuery } from "@tanstack/react-query";
import type { ChangeOptions } from "@/app/screens/resources/api";
import type { Resource } from "@/app/screens/resources/kinds";
import { resourcesKey, useResourceUpdates } from "@/app/screens/resources/queries";
import { type ApiClient, type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import { kindNames } from "./links";

export { kindNames, paths } from "./links";

export type UPSSpec = Schemas["HomeUPSSpec"];
export type UPSStatus = Schemas["HomeUPSStatus"];
export type UPSReading = Schemas["HomeUPSReading"];
export type VPNSpec = Schemas["HomeVPNSpec"];
export type VPNStatus = Schemas["HomeVPNStatus"];
export type PeerSpec = Schemas["HomeVPNPeerSpec"];
export type PeerStatus = Schemas["HomeVPNPeerStatus"];
export type PeerBody = Schemas["HomePeerBody"];
export type PeerKeys = Schemas["HomePeerKeys"];
export type MeshSpec = Schemas["HomeMeshSpec"];
export type MeshStatus = Schemas["HomeMeshStatus"];
export type MeshUserSpec = Schemas["HomeMeshUserSpec"];
export type MeshUserStatus = Schemas["HomeMeshUserStatus"];
export type MeshNode = Schemas["HomeMeshNode"];
export type MeshKey = Schemas["HomeMeshKey"];
export type NewMeshKey = Schemas["MeshKeyOutputBody"];
export type MeshKeyBody = Schemas["MeshKeyInputBody"];
export type WakeSpec = Schemas["HomeWakeDeviceSpec"];
export type WakeStatus = Schemas["HomeWakeDeviceStatus"];
export type NameSpec = Schemas["HomeDynamicDNSSpec"];
export type NameStatus = Schemas["HomeDynamicDNSStatus"];
export type PublicAddresses = Schemas["HomePublicAddresses"];
export type SensorsSpec = Schemas["HomeSensorsSpec"];
export type SensorsStatus = Schemas["HomeSensorsStatus"];
export type SensorsView = Schemas["HomeSensorsView"];
export type SensorReading = Schemas["SensorReading"];
export type SensorState = Schemas["HomeSensorState"];
export type AppSpec = Schemas["HomeSSOAppSpec"];
export type AppStatus = Schemas["HomeSSOAppStatus"];
export type ClientSpec = Schemas["HomeOIDCClientSpec"];
export type ClientStatus = Schemas["HomeOIDCClientStatus"];
export type Person = Schemas["HomePerson"];
export type OIDCInfo = Schemas["HomeOIDCInfo"];

/** A resource's settings and what Racksail last saw of it, as the kind's types. */
export function partsOf<S, T>(
  resource: Pick<Resource, "spec" | "status">,
): {
  spec: S;
  status: T;
} {
  return { spec: (resource.spec ?? {}) as S, status: (resource.status ?? {}) as T };
}

/*
 * What Racksail reads from the machine now, a UPS, the sensors or the mesh
 * network's devices, is asked for again whenever the resource stream says
 * the resource's status changed: the panel reads each of them every few
 * seconds or minutes and records what it saw there. The queries sit under
 * their kind's key, which the stream's notices reload.
 */

/** What a UPS reports now, read again each time Racksail records a reading of it. */
export function useUPSReading(id: string) {
  const api = useApi();
  useResourceUpdates(kindNames.ups, id);
  return useQuery({
    queryKey: [...resourcesKey(kindNames.ups), "reading", id],
    queryFn: () => unwrap(api.GET("/api/v1/home/ups/{id}/readings", { params: { path: { id } } })),
  });
}

/** What the sensors read now, with the alerts of their limits, read again each time Racksail reads them. */
export function useSensors(enabled = true) {
  const api = useApi();
  useResourceUpdates(enabled ? kindNames.sensors : undefined);
  return useQuery({
    queryKey: [...resourcesKey(kindNames.sensors), "readings"],
    queryFn: () => unwrap(api.GET("/api/v1/home/sensor-readings")),
    enabled,
  });
}

/** The addresses the internet sees this server at. */
export function usePublicAddress(enabled = true) {
  const api = useApi();
  return useQuery({
    queryKey: ["home", "public-address"],
    queryFn: () => unwrap(api.GET("/api/v1/home/public-address")),
    staleTime: 60_000,
    enabled,
  });
}

/** The query of the mesh network's devices, which changing one reloads. */
export const meshNodesKey = [...resourcesKey(kindNames.mesh), "nodes"] as const;

/** The devices of the mesh network, read from Headscale again each time Racksail counts them. */
export function useMeshNodes(enabled = true) {
  const api = useApi();
  useResourceUpdates(enabled ? kindNames.mesh : undefined);
  return useQuery({
    queryKey: meshNodesKey,
    queryFn: () => unwrap(api.GET("/api/v1/home/mesh/nodes")),
    enabled,
  });
}

/** A mesh user's pre-auth keys, by their first characters. */
export function useMeshKeys(user: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["home", "mesh-users", user, "keys"],
    queryFn: async () =>
      (
        await unwrap(
          api.GET("/api/v1/home/mesh-users/{id}/keys", { params: { path: { id: user } } }),
        )
      ).keys ?? [],
  });
}

/** The outside DNS services add-ons bring. */
export function useDNSProviders() {
  const api = useApi();
  return useQuery({
    queryKey: ["home", "dns-providers"],
    queryFn: async () => (await unwrap(api.GET("/api/v1/home/dns-providers"))).providers ?? [],
    staleTime: 60_000,
  });
}

/** Who may use an app behind sign-in or an OpenID Connect app. */
export function useAccess(resource: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["home", "access", resource],
    queryFn: () => unwrap(api.GET("/api/v1/home/access", { params: { query: { resource } } })),
  });
}

/** How apps sign in with Racksail. */
export function useOIDCProvider() {
  const api = useApi();
  return useQuery({
    queryKey: ["home", "oidc-provider"],
    queryFn: () => unwrap(api.GET("/api/v1/home/oidc-provider")),
    staleTime: 300_000,
  });
}

/** The query and header that make a call a dry run, or done once. */
function keyed(options: ChangeOptions) {
  return {
    ...(options.dryRun ? { query: { dryRun: true } } : {}),
    ...(options.idempotencyKey ? { header: { "Idempotency-Key": options.idempotencyKey } } : {}),
  };
}

/**
 * Adds a peer to a VPN with keys the panel makes: a dry run answers with
 * the change set alone, and once applied the answer holds the peer's
 * configuration, shown this once.
 */
export async function addPeer(
  api: ApiClient,
  vpn: string,
  body: PeerBody,
  dryRun: boolean,
): Promise<PeerKeys> {
  return unwrap(
    api.POST("/api/v1/home/vpns/{id}/peers", {
      params: { path: { id: vpn }, ...(dryRun ? { query: { dryRun: true } } : {}) },
      body,
    }),
  );
}

/** Gives a peer new keys, whose configuration the answer shows once. */
export async function rekeyPeer(api: ApiClient, peer: string, dryRun: boolean): Promise<PeerKeys> {
  return unwrap(
    api.POST("/api/v1/home/vpn-peers/{id}/rekey", {
      params: { path: { id: peer }, ...(dryRun ? { query: { dryRun: true } } : {}) },
    }),
  );
}

/** A peer's configuration without its private key, for a device that made its own. */
export async function peerConfig(api: ApiClient, peer: string) {
  return unwrap(api.GET("/api/v1/home/vpn-peers/{id}/config", { params: { path: { id: peer } } }));
}

/** Makes a pre-auth key for a mesh user, shown once. */
export async function createMeshKey(
  api: ApiClient,
  user: string,
  body: MeshKeyBody,
): Promise<NewMeshKey> {
  return unwrap(
    api.POST("/api/v1/home/mesh-users/{id}/keys", { params: { path: { id: user } }, body }),
  );
}

/** Makes one of a mesh user's keys stop working now. */
export async function expireMeshKey(
  api: ApiClient,
  user: string,
  key: number,
  options: ChangeOptions = {},
) {
  return unwrap(
    api.POST("/api/v1/home/mesh-users/{id}/keys/{key}/expire", {
      params: { path: { id: user, key }, ...keyed(options) },
    }),
  );
}

/** Removes a device from the mesh network. */
export async function removeMeshNode(api: ApiClient, node: number, options: ChangeOptions = {}) {
  return unwrap(
    api.DELETE("/api/v1/home/mesh/nodes/{node}", { params: { path: { node }, ...keyed(options) } }),
  );
}

/** Approves the networks a device routes for the others; none takes them back. */
export async function approveRoutes(
  api: ApiClient,
  node: number,
  routes: string[],
  options: ChangeOptions = {},
) {
  return unwrap(
    api.PUT("/api/v1/home/mesh/nodes/{node}/routes", {
      params: { path: { node }, ...keyed(options) },
      body: { routes },
    }),
  );
}

/** The change set of a peer answer, for the change dialog. */
export function changeSetOf(keys: PeerKeys): ChangeSet {
  return keys.changeSet as unknown as ChangeSet;
}

/** Makes text into a file the browser saves, such as a peer's configuration. */
export function download(fileName: string, text: string): void {
  const url = URL.createObjectURL(new Blob([text], { type: "text/plain" }));
  const link = document.createElement("a");
  link.href = url;
  link.download = fileName;
  link.rel = "noopener";
  document.body.append(link);
  link.click();
  link.remove();
  URL.revokeObjectURL(url);
}
