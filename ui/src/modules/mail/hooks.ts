import { useQuery } from "@tanstack/react-query";
import { usePermission } from "@/app/modules";
import { type Kind, useKinds } from "@/app/screens/resources/kinds";
import { resourcesKey, useResourceUpdates } from "@/app/screens/resources/queries";
import { useApi } from "@/lib/api/context";
import {
  getDomain,
  getMailbox,
  getServer,
  getWebmail,
  kinds,
  type ListQuery,
  listAliases,
  listAppPasswords,
  listAutoresponders,
  listDomains,
  listFilters,
  listImports,
  listMailboxes,
} from "./api";

// The module's resources load through the queries of their kinds, so the
// resource stream that keeps the panel's own screens current keeps these
// current too, and a change applied anywhere shows here.

type Lister<T> = (api: ReturnType<typeof useApi>, q: ListQuery) => Promise<T[]>;

function useList<T>(kind: string, list: Lister<T>, q: ListQuery, enabled = true) {
  const api = useApi();
  useResourceUpdates(kind);
  return useQuery({
    queryKey: [...resourcesKey(kind), "mail", q],
    queryFn: () => list(api, q),
    enabled,
  });
}

export const useDomains = (q: ListQuery = {}, enabled = true) =>
  useList(kinds.domain, listDomains, q, enabled);
export const useMailboxes = (q: ListQuery = {}, enabled = true) =>
  useList(kinds.mailbox, listMailboxes, q, enabled);
export const useAliases = (q: ListQuery = {}, enabled = true) =>
  useList(kinds.alias, listAliases, q, enabled);
export const useAutoresponders = (q: ListQuery = {}, enabled = true) =>
  useList(kinds.autoresponder, listAutoresponders, q, enabled);
export const useFilters = (q: ListQuery = {}, enabled = true) =>
  useList(kinds.filter, listFilters, q, enabled);
export const useAppPasswords = (q: ListQuery = {}, enabled = true) =>
  useList(kinds.appPassword, listAppPasswords, q, enabled);
export const useImports = (q: ListQuery = {}, enabled = true) =>
  useList(kinds.import, listImports, q, enabled);

/** One domain, kept current. */
export function useDomain(id: string) {
  const api = useApi();
  useResourceUpdates(kinds.domain, id);
  return useQuery({
    queryKey: [...resourcesKey(kinds.domain), "mail-one", id],
    queryFn: () => getDomain(api, id),
  });
}

/** One mailbox, kept current. */
export function useMailbox(id: string) {
  const api = useApi();
  useResourceUpdates(kinds.mailbox, id);
  return useQuery({
    queryKey: [...resourcesKey(kinds.mailbox), "mail-one", id],
    queryFn: () => getMailbox(api, id),
  });
}

/** The mail server's settings, for those who may read them; null before the first domain. */
export function useServer() {
  const api = useApi();
  const allowed = usePermission();
  const may = allowed(`${kinds.server}.read`);
  useResourceUpdates(may ? kinds.server : undefined);
  return useQuery({
    queryKey: [...resourcesKey(kinds.server), "mail"],
    queryFn: () => getServer(api),
    enabled: may,
  });
}

/** Webmail's settings, for those who may read them; null while it isn't set up. */
export function useWebmail() {
  const api = useApi();
  const allowed = usePermission();
  const may = allowed(`${kinds.webmail}.read`);
  useResourceUpdates(may ? kinds.webmail : undefined);
  return useQuery({
    queryKey: [...resourcesKey(kinds.webmail), "mail"],
    queryFn: () => getWebmail(api),
    enabled: may,
  });
}

/** The module's kinds as the panel describes them, by name. */
export function useMailKinds(): Partial<Record<string, Kind>> {
  const list = useKinds().data ?? [];
  const out: Partial<Record<string, Kind>> = {};
  for (const k of list) {
    if (k.module === "mail") {
      out[k.name] = k;
    }
  }
  return out;
}
