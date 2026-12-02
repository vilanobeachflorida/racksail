import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { usePermission } from "@/app/modules";
import { listResources } from "@/app/screens/resources/api";
import { type Kind, type Resource, useKinds } from "@/app/screens/resources/kinds";
import { useResource, useResourceList } from "@/app/screens/resources/queries";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { kindNames } from "./links";

export { kindNames, paths } from "./links";

export type ShareSpec = Schemas["SharesShareSpec"];
export type ShareStatus = Schemas["SharesShareStatus"];
export type UserSpec = Schemas["SharesUserSpec"];
export type UserStatus = Schemas["SharesUserStatus"];
export type GroupSpec = Schemas["SharesGroupSpec"];
export type GroupStatus = Schemas["SharesGroupStatus"];
export type Grant = Schemas["SharesGrant"];
export type NFSClient = Schemas["SharesNFSClient"];
export type Pool = Schemas["SharesPool"];

/** A resource of one of the module's kinds, with its typed settings and status. */
export interface Typed<S, T> {
  id: string;
  revision: number;
  createdAt: string;
  deletedAt?: string;
  scope?: Resource["scope"];
  spec: S;
  status?: T;
}

export type Share = Typed<ShareSpec, ShareStatus>;
export type ShareUser = Typed<UserSpec, UserStatus>;
export type ShareGroup = Typed<GroupSpec, GroupStatus>;

/** A typed resource as the generic screens and changes see it. */
export function asResource(r: Typed<unknown, unknown>): Resource {
  return r as unknown as Resource;
}

/** The module's kinds, once the panel has described them. */
export function useShareKinds(): {
  share?: Kind;
  user?: Kind;
  group?: Kind;
  isPending: boolean;
  isError: boolean;
  error: unknown;
  refetch: () => void;
} {
  const kinds = useKinds();
  return useMemo(() => {
    const find = (name: string) => kinds.data?.find((k) => k.name === name);
    const share = find(kindNames.share);
    const user = find(kindNames.user);
    const group = find(kindNames.group);
    return {
      ...(share ? { share } : {}),
      ...(user ? { user } : {}),
      ...(group ? { group } : {}),
      isPending: kinds.isPending,
      isError: kinds.isError,
      error: kinds.error,
      refetch: () => void kinds.refetch(),
    };
  }, [kinds.data, kinds.isPending, kinds.isError, kinds.error, kinds.refetch]);
}

/** The shares the person can see, kept current. */
export function useShares() {
  const kinds = useShareKinds();
  const list = useResourceList(kinds.share);
  const shares = useMemo(
    () => ((list.data?.items ?? []) as unknown as Share[]).filter((s) => !s.deletedAt),
    [list.data],
  );
  return { kind: kinds.share, ...list, isPending: list.isPending || kinds.isPending, shares };
}

/** One share, kept current; nothing is asked for without an ID, as for a new share. */
export function useShare(id: string | undefined) {
  const kinds = useShareKinds();
  const one = useResource(kinds.share, id);
  return {
    kind: kinds.share,
    ...one,
    isPending: one.isPending || kinds.isPending,
    share: one.data as unknown as Share | undefined,
  };
}

/** The share users the person can see, kept current. */
export function useShareUsers() {
  const kinds = useShareKinds();
  const list = useResourceList(kinds.user);
  const users = useMemo(
    () =>
      ((list.data?.items ?? []) as unknown as ShareUser[])
        .filter((u) => !u.deletedAt)
        .sort((a, b) => a.spec.name.localeCompare(b.spec.name)),
    [list.data],
  );
  return { kind: kinds.user, ...list, isPending: list.isPending || kinds.isPending, users };
}

/** The share groups the person can see, kept current. */
export function useShareGroups() {
  const kinds = useShareKinds();
  const list = useResourceList(kinds.group);
  const groups = useMemo(
    () =>
      ((list.data?.items ?? []) as unknown as ShareGroup[])
        .filter((g) => !g.deletedAt)
        .sort((a, b) => a.spec.name.localeCompare(b.spec.name)),
    [list.data],
  );
  return { kind: kinds.group, ...list, isPending: list.isPending || kinds.isPending, groups };
}

/** The pools a new share of the server, or of an account, can keep its data in. */
export function usePools(account: string | undefined) {
  const api = useApi();
  return useQuery({
    queryKey: ["shares", "pools", account ?? ""],
    queryFn: async (): Promise<{ pools: Pool[]; available: boolean }> => {
      const body = await unwrap(
        api.GET("/api/v1/shares/pools", {
          params: { query: account ? { account } : {} },
        }),
      );
      return { pools: body.pools ?? [], available: body.available };
    },
    staleTime: 30_000,
  });
}

/** The accounts the person may see, which shares can belong to. */
export function useAccounts() {
  const api = useApi();
  const kinds = useKinds();
  const account = kinds.data?.find((k) => k.name === "core.account");
  return useQuery({
    queryKey: ["resources", "core.account", "owners"],
    queryFn: async () =>
      account ? (await listResources(api, account, { limit: 1000 })).items : [],
    enabled: kinds.isSuccess,
  });
}

/**
 * Whom new shares, share users and groups can belong to: the accounts the
 * person sees, the one account that is theirs when they make things only
 * for it, and whether they choose.
 */
export function useOwners(): { accounts: Resource[]; only: string; choose: boolean } {
  const allowed = usePermission();
  const accounts = useAccounts();
  return useMemo(() => {
    const list = accounts.data ?? [];
    const only = !allowed("core.account.create") && list.length === 1 ? (list[0]?.id ?? "") : "";
    return { accounts: list, only, choose: list.length > 0 && only === "" };
  }, [accounts.data, allowed]);
}

/** An account's name, for lists of owners. */
export function accountName(account: Resource | undefined, id = ""): string {
  const name = (account?.spec as { name?: unknown } | undefined)?.name;
  return typeof name === "string" && name !== "" ? name : (account?.id ?? id);
}

/** The scope of something new that belongs to an account, or to the server. */
export function ownerScope(account: string): NonNullable<Resource["scope"]> {
  return (account ? { level: "account", id: account } : { level: "server" }) as NonNullable<
    Resource["scope"]
  >;
}

/** Whether two scopes are the same owner. */
export function sameScope(a: Resource["scope"] | undefined, b: Resource["scope"] | undefined) {
  return (a?.level ?? "server") === (b?.level ?? "server") && (a?.id ?? "") === (b?.id ?? "");
}

/** How a share is reached, in the order the screens show protocols. */
export const protocols = ["smb", "nfs", "webdav"] as const;
export type Protocol = (typeof protocols)[number];

/** The protocols a share is reached over. */
export function protocolsOf(spec: ShareSpec): Protocol[] {
  return protocols.filter((p) => Boolean(spec.protocols?.[p]));
}

/** A Mac's address of a share reached over SMB, from Windows' one. */
export function macAddress(smb: string): string {
  const parts = smb.replace(/^\\\\/, "").split("\\");
  return `smb://${parts.map(encodeURIComponent).join("/")}`;
}

/** What a share takes against its quota, between 0 and 1, or undefined without a quota. */
export function quotaShare(share: Share): number | undefined {
  const quota = share.spec.quotaBytes ?? 0;
  if (quota <= 0) {
    return undefined;
  }
  return Math.min((share.status?.usedBytes ?? 0) / quota, 1);
}
