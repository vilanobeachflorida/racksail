import { useQueries, useQueryClient } from "@tanstack/react-query";
import { useEffect, useMemo, useRef } from "react";
import type { ApiClient } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { useLiveEvents } from "@/lib/live";
import { listResources } from "./api";
import { type Kind, kindOfId, type Resource, useKinds } from "./kinds";
import {
  isForbidden,
  listCap,
  type Notice,
  pageSize,
  resourceStream,
  resourcesKey,
  settle,
} from "./queries";

/** A resource as a list of names has it: its ID, its kind and the field that names it. */
export type NamedResource = Pick<Resource, "id" | "kind" | "spec">;

/** What useResourceNames knows of one of its IDs. */
export interface ResourceName {
  /** The kind its ID names, when the panel has it. */
  kind?: Kind;
  /** The resource, when the person may see it. */
  resource?: NamedResource;
  /** Whether it's still being looked up. */
  pending: boolean;
}

/** Looks up what names a resource, given its ID. */
export type ResourceNames = (id: string) => ResourceName;

const namesKey = (kind: string) => [...resourcesKey(kind), "names"] as const;

/**
 * The resources of a kind the person can see, up to listCap, by ID, each
 * cut to what names it, and none of a kind they may not see at all. Those
 * being removed are among them, as what they used may still show them.
 */
async function listNames(api: ApiClient, kind: Kind): Promise<Record<string, NamedResource>> {
  const fields = ["id", ...(kind.ui.titleField ? [`spec.${kind.ui.titleField}`] : [])].join(",");
  const named: Record<string, NamedResource> = {};
  let loaded = 0;
  let cursor: string | undefined;
  try {
    do {
      const page = await listResources(api, kind, {
        fields,
        includeDeleted: true,
        limit: pageSize,
        ...(cursor ? { cursor } : {}),
      });
      for (const resource of page.items) {
        named[resource.id] = resource;
      }
      loaded += page.items.length;
      cursor = page.next;
    } while (cursor && loaded < listCap);
  } catch (error) {
    if (isForbidden(error)) {
      return {};
    }
    throw error;
  }
  return named;
}

/**
 * Names the resources of some IDs, for a screen that names many of them at
 * once: one list of each kind among them loads, cut to the field that
 * names its resources, however many IDs there are, and one subscription
 * keeps the lists current as resources come, go and are renamed. An ID its
 * kind's list doesn't have is of a resource the person may not see, or of
 * one past the list's first listCap.
 */
export function useResourceNames(ids: readonly string[]): ResourceNames {
  const api = useApi();
  const queryClient = useQueryClient();
  const kinds = useKinds();
  // IDs have no spaces, and the same IDs in any order name the same kinds.
  const idKey = [...new Set(ids)].sort().join(" ");
  const wanted = useMemo(() => {
    const found = new Map<string, Kind>();
    for (const id of idKey.split(" ")) {
      const kind = kindOfId(kinds.data ?? [], id);
      if (kind) {
        found.set(kind.name, kind);
      }
    }
    return [...found.values()].sort((a, b) => a.name.localeCompare(b.name));
  }, [idKey, kinds.data]);
  const lists = useQueries({
    queries: wanted.map((kind) => ({
      queryKey: namesKey(kind.name),
      queryFn: () => listNames(api, kind),
      // The subscription says when they change.
      staleTime: Number.POSITIVE_INFINITY,
    })),
  });

  const timers = useRef(new Map<string, ReturnType<typeof setTimeout>>());
  useEffect(() => {
    const waiting = timers.current;
    return () => {
      for (const timer of waiting.values()) {
        clearTimeout(timer);
      }
      waiting.clear();
    };
  }, []);
  // After a moment, so a burst of writes loads a list once.
  const reload = (kind: string) => {
    if (timers.current.has(kind)) {
      return;
    }
    timers.current.set(
      kind,
      setTimeout(() => {
        timers.current.delete(kind);
        void queryClient.invalidateQueries({ queryKey: namesKey(kind), exact: true });
      }, settle),
    );
  };
  const watched = new Set(wanted.map((kind) => kind.name));
  useLiveEvents<Notice>(
    watched.size > 0 ? resourceStream : null,
    ["notice"],
    (event) => {
      // Statuses, which reconcilers write all the time, rename nothing.
      if (event.data.op !== "status" && watched.has(event.data.kind)) {
        reload(event.data.kind);
      }
    },
    () => {
      for (const kind of watched) {
        reload(kind);
      }
    },
  );

  return (id) => {
    if (kinds.isPending) {
      return { pending: true };
    }
    const kind = kindOfId(kinds.data ?? [], id);
    const list = kind ? lists[wanted.findIndex((k) => k.name === kind.name)] : undefined;
    if (!kind || !list) {
      return kind ? { kind, pending: false } : { pending: false };
    }
    const resource = list.data?.[id];
    return resource ? { kind, resource, pending: false } : { kind, pending: list.isPending };
  };
}
