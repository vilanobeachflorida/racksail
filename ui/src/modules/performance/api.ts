import { useQuery, useQueryClient } from "@tanstack/react-query";
import { useRef } from "react";
import type { ChangeOptions } from "@/app/screens/resources/api";
import { type Kind, type Resource, useKinds } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import { type ApiClient, type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { streams } from "@/lib/api/operations";
import type { ChangeSet } from "@/lib/changes";
import { useLiveEvents } from "@/lib/live";
import { kindNames } from "./links";

export type Suggestion = Schemas["PerformanceSuggestion"];
export type Evidence = Schemas["PerformanceEvidence"];
export type Findings = Schemas["PerformanceFindings"];
export type TargetPerformance = Schemas["PerformanceTargetPerformance"];
export type MetricInfo = Schemas["PerformanceMetricInfo"];
export type Defaults = Schemas["PerformanceDefaults"];
export type ShippedPreset = Schemas["PerformanceShippedPreset"];
export type RequestDigest = Schemas["PerformanceRequestDigest"];
export type ComparisonSpec = Schemas["PerformanceComparisonSpec"];
export type ComparisonStatus = Schemas["PerformanceComparisonStatus"];
export type MetricResult = Schemas["PerformanceMetricResult"];
export type CapacityTestSpec = Schemas["PerformanceCapacityTestSpec"];
export type CapacityTestStatus = Schemas["PerformanceCapacityTestStatus"];
export type LoadStep = Schemas["PerformanceLoadStep"];
export type PresetSpec = Schemas["PerformancePresetSpec"];
export type PresetStatus = Schemas["PerformancePresetStatus"];
export type ObjectCacheSpec = Schemas["PerformanceObjectCacheSpec"];
export type ObjectCacheStatus = Schemas["PerformanceObjectCacheStatus"];
export type ImageOptimizationSpec = Schemas["PerformanceImageOptimizationSpec"];
export type ImageOptimizationStatus = Schemas["PerformanceImageOptimizationStatus"];

export { kindNames, paths } from "./links";

/** A resource's settings and status, as the kind's types say. */
export function partsOf<S, T>(resource: Pick<Resource, "spec" | "status">): { spec: S; status: T } {
  return { spec: (resource.spec ?? {}) as S, status: (resource.status ?? {}) as T };
}

/** The kinds the module's screens show, once they have loaded. */
export function usePerformanceKinds() {
  const kinds = useKinds();
  const find = (name: string): Kind | undefined => kinds.data?.find((k) => k.name === name);
  return {
    profile: find(kindNames.profile),
    preset: find(kindNames.preset),
    comparison: find(kindNames.comparison),
    capacityTest: find(kindNames.capacityTest),
    objectCache: find(kindNames.objectCache),
    images: find(kindNames.images),
    site: find(kindNames.site),
    server: find(kindNames.server),
    isPending: kinds.isPending,
    isError: kinds.isError,
    error: kinds.error,
    refetch: () => void kinds.refetch(),
  };
}

/** What the module's screens read of a site. */
export interface SiteSummary {
  id: string;
  scope: Resource["scope"];
  name: string;
  php: boolean;
  /** The names the edge serves it at, without wildcards. */
  hosts: string[];
  pageCache: boolean;
}

function siteSummary(r: Resource): SiteSummary {
  const spec = (r.spec ?? {}) as {
    name?: string;
    stack?: string;
    rules?: { cache?: { enabled?: boolean } };
  };
  const status = (r.status ?? {}) as { hosts?: string[] | null };
  return {
    id: r.id,
    scope: r.scope,
    name: spec.name ?? r.id,
    php: spec.stack === "php",
    hosts: (status.hosts ?? []).filter((h) => !h.startsWith("*.")),
    pageCache: spec.rules?.cache?.enabled === true,
  };
}

/** The sites the person may see, by name; none when the web module is off. */
export function useSites() {
  const kinds = usePerformanceKinds();
  const list = useResourceList(kinds.site);
  const off = !kinds.isPending && !kinds.site;
  const sites = (list.data?.items ?? [])
    .filter((r) => !r.deletedAt)
    .map(siteSummary)
    .sort((a, b) => a.name.localeCompare(b.name));
  return {
    sites,
    isPending: kinds.isPending || (!off && list.isPending),
    error: kinds.error ?? list.error,
    refetch: () => {
      kinds.refetch();
      void list.refetch();
    },
  };
}

/** The query keys of what the module measures. */
const measured = ["performance", "measured"] as const;

/**
 * Reads again what the module measured whenever it says something changed:
 * a suggestion found, a comparison decided, a change made by auto-tune or
 * to one of its resources. A burst of events reads once.
 */
export function useMeasuredUpdates() {
  const queryClient = useQueryClient();
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const reload = () => {
    if (!timer.current) {
      timer.current = setTimeout(() => {
        timer.current = null;
        void queryClient.invalidateQueries({ queryKey: measured });
      }, 250);
    }
  };
  useLiveEvents<{ type?: string }>(
    `${streams.events}?type=performance.*`,
    ["event"],
    () => reload(),
    reload,
  );
}

/** What the rules suggest now, for the targets the person may see. */
export function useSuggestions(query: { target?: string; account?: string } = {}) {
  const api = useApi();
  useMeasuredUpdates();
  return useQuery({
    queryKey: [...measured, "suggestions", query],
    queryFn: async () =>
      (
        await unwrap(
          api.GET("/api/v1/performance/suggestions", {
            params: {
              query: {
                ...(query.target ? { target: query.target } : {}),
                ...(query.account ? { account: query.account } : {}),
              },
            },
          }),
        )
      ).suggestions ?? [],
  });
}

/** How a site or a database server performs, over the hours asked for. */
export function useTarget(id: string, hours = 24) {
  const api = useApi();
  useMeasuredUpdates();
  return useQuery({
    queryKey: [...measured, "target", id, hours],
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/performance/targets/{id}", { params: { path: { id }, query: { hours } } }),
      ),
    // Another span keeps showing the last one's until its own loads.
    placeholderData: (previous) => (previous?.target === id ? previous : undefined),
  });
}

/** The defaults measured for the server, for who may see them. */
export function useDefaults(enabled = true) {
  const api = useApi();
  useMeasuredUpdates();
  return useQuery({
    queryKey: [...measured, "defaults"],
    queryFn: () => unwrap(api.GET("/api/v1/performance/defaults")),
    enabled,
  });
}

/**
 * The app presets the module ships. Who may only see an account's sites
 * names it, as the presets are read on its behalf.
 */
export function useAppPresets(account?: string, enabled = true) {
  const api = useApi();
  return useQuery({
    enabled,
    queryKey: ["performance", "app-presets", account ?? ""],
    queryFn: async () =>
      (
        await unwrap(
          api.GET("/api/v1/performance/app-presets", {
            params: { query: account ? { account } : {} },
          }),
        )
      ).presets ?? [],
    staleTime: Number.POSITIVE_INFINITY,
  });
}

/** The query and header that make a change a dry run, or apply it once. */
function changeParams(options: ChangeOptions) {
  return {
    ...(options.dryRun ? { query: { dryRun: true } } : {}),
    ...(options.idempotencyKey ? { header: { "Idempotency-Key": options.idempotencyKey } } : {}),
  };
}

/** Applies a suggestion with its before-and-after comparison. */
export async function applySuggestion(
  api: ApiClient,
  id: string,
  options: ChangeOptions = {},
): Promise<ChangeSet> {
  return (await unwrap(
    api.POST("/api/v1/performance/suggestions/{id}/apply", {
      params: { path: { id }, ...changeParams(options) },
    }),
  )) as unknown as ChangeSet;
}

/** Turns a site's page cache on with what its app wants. */
export async function turnOnPageCache(
  api: ApiClient,
  site: string,
  options: ChangeOptions = {},
): Promise<ChangeSet> {
  return (await unwrap(
    api.POST("/api/v1/performance/sites/{id}/page-cache", {
      params: { path: { id: site }, ...changeParams(options) },
    }),
  )) as unknown as ChangeSet;
}

/** Gives a site an object cache. */
export async function addObjectCache(
  api: ApiClient,
  site: string,
  body: { engine?: "valkey" | "memcached"; memoryMB?: number },
  options: ChangeOptions = {},
): Promise<ChangeSet> {
  return (await unwrap(
    api.POST("/api/v1/performance/sites/{id}/object-cache", {
      params: { path: { id: site }, ...changeParams(options) },
      body,
    }),
  )) as unknown as ChangeSet;
}

/** Optimizes a site's images now, setting it up the first time. */
export async function optimizeImages(
  api: ApiClient,
  site: string,
  body: {
    lossy?: boolean;
    quality?: number;
    webp?: boolean;
    schedule?: "off" | "daily" | "weekly";
  },
  options: ChangeOptions = {},
): Promise<ChangeSet> {
  return (await unwrap(
    api.POST("/api/v1/performance/sites/{id}/images", {
      params: { path: { id: site }, ...changeParams(options) },
      body,
    }),
  )) as unknown as ChangeSet;
}

/** Installs one of the module's app presets on a site. */
export async function installPreset(
  api: ApiClient,
  preset: string,
  site: Pick<Resource, "id" | "scope">,
  options: ChangeOptions = {},
): Promise<ChangeSet> {
  return (await unwrap(
    api.POST("/api/v1/catalog/install", {
      params: changeParams(options),
      body: {
        module: "performance",
        item: preset,
        scope: site.scope,
        inputs: { site: site.id },
      },
    }),
  )) as unknown as ChangeSet;
}

/** Measures a site or a database server now. */
export async function measureTarget(api: ApiClient, id: string): Promise<Findings> {
  return unwrap(api.POST("/api/v1/performance/targets/{id}/measure", { params: { path: { id } } }));
}
