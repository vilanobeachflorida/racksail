import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { useEffect, useRef } from "react";
import { useApi } from "@/lib/api/context";
import { streams } from "@/lib/api/operations";
import type { paths } from "@/lib/api/schema";
import type { TimelineEvent } from "@/lib/events";
import { useLiveEvents } from "@/lib/live";
import { type BanList, getInventory, getPendingChange, listBans, type PendingChange } from "./api";

/*
 * The module's own data, kept current by the panel's streams. The home
 * card uses these too, so they stay apart from the generic screens' code.
 */

/** The queries of the module's own operations start with this. */
export const networkKey = ["network"] as const;

/** Where the panel says which resources changed. */
const resourceStream = "/api/v1/resources/stream" satisfies keyof paths;

/** The events after which what the network screens show may have changed. */
const changes = /^(?:network\.|core\.network\.)/;

/**
 * Loads the module's own data again when the panel says something about
 * the network changed: one of its resources, a ban, or a change kept or
 * rolled back. A burst of them loads once, after a moment.
 */
export function useNetworkUpdates() {
  const queryClient = useQueryClient();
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
      void queryClient.invalidateQueries({ queryKey: networkKey });
    }, 250);
  };
  useLiveEvents<TimelineEvent>(
    streams.events,
    ["event"],
    (event) => {
      if (changes.test(event.data.type)) {
        reload();
      }
    },
    reload,
  );
  useLiveEvents<{ kind: string }>(
    resourceStream,
    ["notice"],
    (event) => {
      if (event.data.kind.startsWith("network.")) {
        reload();
      }
    },
    reload,
  );
}

/** The server's interfaces, addresses and routes as they are now. */
export function useInventory() {
  const api = useApi();
  return useQuery({ queryKey: [...networkKey, "inventory"], queryFn: () => getInventory(api) });
}

/** The network change waiting to be kept, or null. */
export function usePendingChange() {
  const api = useApi();
  return useQuery({ queryKey: [...networkKey, "pending"], queryFn: () => getPendingChange(api) });
}

/** The events after which a change may wait to be kept, or no longer. */
const pendingEvents = /^(?:network\.change\.pending|core\.network\.)/;

/**
 * The network change waiting to be kept, kept current by the panel's
 * events, wherever in the panel someone is: one waits as soon as it is
 * applied, and no longer once it is kept or the server went back.
 */
export function usePendingWatch(): PendingChange | null {
  const queryClient = useQueryClient();
  const pending = usePendingChange();
  const reload = () => void queryClient.invalidateQueries({ queryKey: [...networkKey, "pending"] });
  useLiveEvents<TimelineEvent>(
    streams.events,
    ["event"],
    (event) => {
      if (pendingEvents.test(event.data.type)) {
        reload();
      }
    },
    reload,
  );
  return pending.data ?? null;
}

/** The bans in force, a page at a time, since a wave of attempts can ban thousands. */
export function useBans() {
  const api = useApi();
  return useInfiniteQuery({
    queryKey: [...networkKey, "bans"],
    queryFn: ({ pageParam }) => listBans(api, pageParam || undefined),
    initialPageParam: "",
    getNextPageParam: (last: BanList) => last.next || undefined,
  });
}
