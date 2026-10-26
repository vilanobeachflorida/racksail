import type { Resource } from "@/app/screens/resources/kinds";
import { type ApiClient, type Schemas, unwrap } from "@/lib/api/client";

/*
 * The network module's own operations, beyond those every kind has: what
 * the server's network looks like now, the change waiting to be kept,
 * the bans in force and the checks run on demand.
 */

export type Inventory = Schemas["NetworkInventory"];
export type InventoryInterface = Schemas["NetworkInventoryInterface"];
export type InventoryAddress = Schemas["NetworkInventoryAddress"];
export type SystemRoute = Schemas["Route"];
export type PendingChange = Schemas["NetworkPendingChange"];
export type Ban = Schemas["NetworkBan"];
export type BanList = Schemas["NetworkBanList"];
export type AddressCheck = Schemas["NetworkAddressCheck"];
export type MailCheck = Schemas["NetworkMailCheck"];

export type SettingsSpec = Schemas["NetworkSettingsSpec"];
export type SettingsStatus = Schemas["NetworkSettingsStatus"];
export type InterfaceSpec = Schemas["NetworkInterfaceSpec"];
export type InterfaceStatus = Schemas["NetworkInterfaceStatus"];
export type AddressSpec = Schemas["NetworkAddressSpec"];
export type AddressStatus = Schemas["NetworkAddressStatus"];
export type RouteSpec = Schemas["NetworkRouteSpec"];
export type RouteStatus = Schemas["NetworkRouteStatus"];
export type BridgeSpec = Schemas["NetworkBridgeSpec"];
export type BridgeStatus = Schemas["NetworkBridgeStatus"];
export type FirewallSpec = Schemas["NetworkFirewallSpec"];
export type FirewallStatus = Schemas["NetworkFirewallStatus"];
export type OpenPort = Schemas["NetworkOpenPort"];
export type OpeningSpec = Schemas["NetworkOpeningSpec"];
export type ProviderSpec = Schemas["NetworkFailoverProviderSpec"];
export type ProviderStatus = Schemas["NetworkFailoverProviderStatus"];

/** A resource of one of the module's kinds, with its spec and status as the kind has them. */
export type Typed<Spec, Status> = Omit<Resource, "spec" | "status"> & {
  spec: Spec;
  status?: Status;
};

/** The module's kinds, by what the screens call them. */
export const kinds = {
  settings: "network.settings",
  interface: "network.interface",
  address: "network.address",
  route: "network.route",
  bridge: "network.bridge",
  firewall: "network.firewall",
  opening: "network.opening",
  provider: "network.failover_provider",
} as const;

/** How long a network change waits to be kept before the server goes back, in seconds. */
export const probation = 60;

/** The server's interfaces, addresses and routes as they are now. */
export function getInventory(api: ApiClient): Promise<Inventory> {
  return unwrap(api.GET("/api/v1/network/inventory"));
}

/** The network change waiting to be kept, or null when none is. */
export async function getPendingChange(api: ApiClient): Promise<PendingChange | null> {
  const answer = await unwrap(api.GET("/api/v1/network/changes/pending"));
  return answer.pending ?? null;
}

/** Keeps the waiting change; false when it was no longer waiting. */
export async function keepChange(api: ApiClient, token: string): Promise<boolean> {
  const answer = await unwrap(
    api.POST("/api/v1/network/changes/pending/confirm", { body: { token } }),
  );
  return answer.done;
}

/** Goes back to the configuration before the waiting change now; false when it was no longer waiting. */
export async function undoChange(api: ApiClient, token: string): Promise<boolean> {
  const answer = await unwrap(
    api.POST("/api/v1/network/changes/pending/undo", { body: { token } }),
  );
  return answer.done;
}

/** A page of the bans in force, those that last longest first. */
export function listBans(api: ApiClient, cursor?: string, limit = 200): Promise<BanList> {
  return unwrap(
    api.GET("/api/v1/network/bans", {
      params: { query: { limit, ...(cursor ? { cursor } : {}) } },
    }),
  );
}

/** Looks up an address's reverse DNS and checks it against the DNS blocklists now. */
export function checkAddress(api: ApiClient, id: string): Promise<AddressCheck> {
  return unwrap(api.POST("/api/v1/network/addresses/{id}/check", { params: { path: { id } } }));
}

/** Checks now whether mail can leave the server on port 25. */
export function checkMail(api: ApiClient): Promise<MailCheck> {
  return unwrap(api.POST("/api/v1/network/mail-check"));
}
