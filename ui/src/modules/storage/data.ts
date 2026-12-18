import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { type Kind, type Resource, useKinds } from "@/app/screens/resources/kinds";
import {
  isMissing,
  resourcesKey,
  useResource,
  useResourceList,
} from "@/app/screens/resources/queries";
import type { Status } from "@/design/components/ui/states";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";

export type PoolSpec = Schemas["StoragePoolSpec"];
export type PoolStatus = Schemas["StoragePoolStatus"];
export type PoolDisk = Schemas["StoragePoolDisk"];
export type PoolDevice = Schemas["StoragePoolDeviceStatus"];
export type PoolType = PoolSpec["type"];
export type PoolLayout = NonNullable<PoolSpec["layout"]>;
export type Schedule = Schemas["Schedule"];
export type DiskSpec = Schemas["StorageDiskSpec"];
export type DiskStatus = Schemas["StorageDiskStatus"];
export type VolumeSpec = Schemas["StorageVolumeSpec"];
export type VolumeStatus = Schemas["StorageVolumeStatus"];
export type SettingsSpec = Schemas["StorageSettingsSpec"];
export type Inventory = Schemas["StorageInventory"];
export type InventoryDisk = Schemas["StorageInventoryDisk"];
export type ImportCandidate = Schemas["StorageImportCandidate"];
export type ZFSState = Schemas["StorageZFSState"];
export type PoolFolders = Schemas["StoragePoolFolders"];
export type PoolFolder = Schemas["StoragePoolFolder"];
export type Health = PoolStatus["health"] | DiskStatus["health"];

/** A resource with its spec and status read as its kind's schemas say. */
export interface Typed<Spec, State> {
  resource: Resource;
  id: string;
  spec: Spec;
  status: State | undefined;
}

export type Pool = Typed<PoolSpec, PoolStatus>;
export type Disk = Typed<DiskSpec, DiskStatus>;
export type Volume = Typed<VolumeSpec, VolumeStatus>;
export type Settings = Typed<SettingsSpec, Schemas["StorageSettingsStatus"]>;

/** The storage module's kinds. */
export const kindNames = {
  disk: "storage.disk",
  pool: "storage.pool",
  volume: "storage.volume",
  settings: "storage.settings",
} as const;

/** The label that says which resource a volume or pool was made for. */
export const ownerLabel = "racksail.com/owner";

export function typed<Spec, State>(resource: Resource): Typed<Spec, State> {
  return {
    resource,
    id: resource.id,
    spec: resource.spec as Spec,
    status: (resource.status ?? undefined) as State | undefined,
  };
}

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

/** Every resource of one of the module's kinds, kept current, read as its schemas say. */
function useTyped<Spec, State>(name: string) {
  const { kind, pending, error } = useKind(name);
  const list = useResourceList(kind);
  const items = useMemo(
    () =>
      (list.data?.items ?? [])
        .filter((r) => !r.deletedAt)
        .map((r) => typed<Spec, State>(r))
        .sort((a, b) => a.id.localeCompare(b.id)),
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

export const usePools = () => useTyped<PoolSpec, PoolStatus>(kindNames.pool);
export const useDisks = () => useTyped<DiskSpec, DiskStatus>(kindNames.disk);
export const useVolumes = () => useTyped<VolumeSpec, VolumeStatus>(kindNames.volume);
export const useSettingsList = () =>
  useTyped<SettingsSpec, Schemas["StorageSettingsStatus"]>(kindNames.settings);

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

/**
 * Whether the resource a volume was made for still keeps its data there,
 * so the volume goes only with it: false once it is gone, true while it
 * is there or the panel can't tell, and undefined for a volume made for
 * nothing.
 */
export function useOwnerKeeps(owner: string | undefined): boolean | undefined {
  const api = useApi();
  const found = useQuery({
    queryKey: [...resourcesKey(kindNames.volume), "owner", owner],
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/resources/{id}", {
          params: { path: { id: owner ?? "" }, query: { fields: "deletedAt" } },
        }),
      ),
    enabled: owner !== undefined,
    retry: false,
  });
  if (owner === undefined) {
    return undefined;
  }
  return !(isMissing(found.error) || found.data?.deletedAt);
}

/*
 * The inventory and ZFS's state load again whenever a pool changes, as
 * their queries sit under the pools' key, which the resource stream
 * refreshes.
 */
export const inventoryKey = [...resourcesKey(kindNames.pool), "inventory"] as const;
export const zfsKey = [...resourcesKey(kindNames.pool), "zfs"] as const;

/** Every disk in the server and what can be taken in, looked at again every minute. */
export function useInventory() {
  const api = useApi();
  return useQuery({
    queryKey: inventoryKey,
    queryFn: () => unwrap(api.GET("/api/v1/storage/inventory")),
    refetchInterval: 60_000,
  });
}

/**
 * The folders at the top of a pool, which the server reads without
 * changing anything. They load again whenever a volume changes, as the one
 * a share makes of a folder does, and when the pool is mounted or isn't.
 */
export function usePoolFolders(pool: string, mounted: boolean) {
  const api = useApi();
  return useQuery({
    queryKey: [...resourcesKey(kindNames.volume), "folders", pool, mounted],
    queryFn: () =>
      unwrap(api.GET("/api/v1/storage/pools/{id}/folders", { params: { path: { id: pool } } })),
  });
}

/** Where ZFS stands on the server. */
export function useZFS() {
  const api = useApi();
  return useQuery({
    queryKey: zfsKey,
    queryFn: () => unwrap(api.GET("/api/v1/storage/zfs")),
  });
}

/** A pool's or disk's health as a status dot shows it. */
export function healthStatus(health: Health | undefined): Status {
  switch (health) {
    case "healthy":
      return "ok";
    case "warning":
    case "degraded":
      return "warning";
    case "failing":
      return "error";
    default:
      return "unknown";
  }
}

/** How full a pool is, from 0 to 1, when it has a size. */
export function usedShare(status: PoolStatus | undefined): number | undefined {
  if (!status?.sizeBytes) {
    return undefined;
  }
  return Math.min(1, (status.usedBytes ?? 0) / status.sizeBytes);
}

/** The pools another pool can keep its cache on: any pool but a parity pool or itself. */
export function cachePools(pools: readonly Pool[], forPool?: string): Pool[] {
  return pools.filter((p) => p.spec.type !== "parity" && p.id !== forPool && !p.spec.readOnly);
}

/** The fewest data disks each layout takes, as the server checks them. */
export const layouts: Record<PoolType, Partial<Record<PoolLayout | "", number>>> = {
  btrfs: { single: 1, raid1: 2, raid1c3: 3, raid10: 4 },
  mdadm: { raid1: 2, raid5: 3, raid6: 4, raid10: 4 },
  zfs: { single: 1, mirror: 2, raidz1: 3, raidz2: 4, raidz3: 5 },
  parity: { "": 1 },
};

/** How many disks a layout can lose and keep its data. */
export function redundancy(type: PoolType, layout: string, data: number, parity: number): number {
  switch (type) {
    case "btrfs":
      return layout === "raid1" || layout === "raid10" ? 1 : layout === "raid1c3" ? 2 : 0;
    case "mdadm":
      return layout === "raid1"
        ? Math.max(0, data - 1)
        : layout === "raid5"
          ? 1
          : layout === "raid6"
            ? 2
            : layout === "raid10"
              ? 1
              : 0;
    case "zfs":
      return layout === "mirror"
        ? Math.max(0, data - 1)
        : layout === "raidz1"
          ? 1
          : layout === "raidz2"
            ? 2
            : layout === "raidz3"
              ? 3
              : 0;
    case "parity":
      return parity;
  }
}

/** About how much a layout can hold, from its data disks' sizes. */
export function usableBytes(type: PoolType, layout: string, sizes: readonly number[]): number {
  if (sizes.length === 0) {
    return 0;
  }
  const total = sizes.reduce((a, b) => a + b, 0);
  const smallest = Math.min(...sizes);
  const n = sizes.length;
  switch (type) {
    case "btrfs":
      return layout === "raid1" || layout === "raid10"
        ? total / 2
        : layout === "raid1c3"
          ? total / 3
          : total;
    case "mdadm":
      return layout === "raid1"
        ? smallest
        : layout === "raid5"
          ? (n - 1) * smallest
          : layout === "raid6"
            ? (n - 2) * smallest
            : (Math.floor(n / 2) || 1) * smallest;
    case "zfs":
      return layout === "mirror"
        ? smallest
        : layout === "raidz1"
          ? (n - 1) * smallest
          : layout === "raidz2"
            ? (n - 2) * smallest
            : layout === "raidz3"
              ? (n - 3) * smallest
              : total;
    case "parity":
      return total;
  }
}

/** A disk's name for people: its label, else its serial. */
export function diskName(spec: Pick<DiskSpec, "label" | "serial">): string {
  return spec.label ? spec.label : spec.serial;
}

/** The disks in the server that a new pool or a burn-in may take: nothing uses them. */
export function freeDisks(inventory: Inventory | undefined): InventoryDisk[] {
  return (inventory?.disks ?? []).filter((d) => d.available && !d.system && d.serial);
}
