import { useQuery } from "@tanstack/react-query";
import { useMemo, useState } from "react";
import { type Kind, type Resource, useKinds } from "@/app/screens/resources/kinds";
import { useResource, useResourceList } from "@/app/screens/resources/queries";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { useLiveEvents } from "@/lib/live";

export type Site = Schemas["WebSite"];
export type SiteSpec = Schemas["WebSiteSpec"];
export type SiteStatus = Schemas["WebSiteStatus"];
export type Release = Schemas["WebRelease"];
export type DomainStatus = Schemas["WebDomainStatus"];
export type RuntimeLines = Schemas["WebRuntimeLines"];
export type RuntimeInfo = Schemas["WebRuntimeInfo"];
export type Preset = Schemas["WebPreset"];
export type LogLine = Schemas["WebLogLine"];
export type SiteUsage = Schemas["WebSiteUsage"];
export type AccountUsage = Schemas["WebAccountUsage"];
export type PreviewSpec = Schemas["WebPreviewSpec"];
export type PreviewStatus = Schemas["WebPreviewStatus"];
export type Stack = NonNullable<SiteSpec["stack"]>;

/** A preview deployment of a branch, as the panel lists it. */
export interface Preview {
  id: string;
  revision: number;
  createdAt: string;
  deletedAt?: string;
  spec: PreviewSpec;
  status?: PreviewStatus;
}

/** The kinds of the module, as the panel describes them. */
export const siteKind = "web.site";
export const runtimeKind = "web.runtime";
export const previewKind = "web.preview";

/** A kind of the module, once the panel has described it. */
export function useWebKind(name: string): Kind | undefined {
  const kinds = useKinds();
  return useMemo(() => kinds.data?.find((k) => k.name === name), [kinds.data, name]);
}

/** The sites the person can see, kept current. */
export function useSites() {
  const kind = useWebKind(siteKind);
  const list = useResourceList(kind);
  return { kind, ...list, sites: (list.data?.items ?? []) as unknown as Site[] };
}

/** One site, kept current. */
export function useSite(id: string) {
  const kind = useWebKind(siteKind);
  const one = useResource(kind, id);
  return { kind, ...one, site: one.data as unknown as Site | undefined };
}

/** A resource as the generic screens see it. */
export function asResource(site: Site): Resource {
  return site as unknown as Resource;
}

/** The runtimes, their lines and the stacks. */
export function useRuntimeLines() {
  const api = useApi();
  return useQuery({
    queryKey: ["web", "runtime-lines"],
    queryFn: () => unwrap(api.GET("/api/v1/web/runtime-lines")),
    staleTime: Number.POSITIVE_INFINITY,
  });
}

/** The framework presets. */
export function usePresets() {
  const api = useApi();
  return useQuery({
    queryKey: ["web", "presets"],
    queryFn: () => unwrap(api.GET("/api/v1/web/presets")),
    staleTime: Number.POSITIVE_INFINITY,
  });
}

/** How many measurements a site's overview keeps for its charts: five minutes' worth. */
export const usageKept = 60;

/**
 * What a site uses: measured once as the screen opens, then every few
 * seconds over the site's usage stream while it stays open. The latest
 * measurement comes with the ones before it, oldest first, for charts.
 */
export function useLiveSiteUsage(id: string) {
  const api = useApi();
  const first = useQuery({
    queryKey: ["web", "usage", id],
    queryFn: () => unwrap(api.GET("/api/v1/web/sites/{id}/usage", { params: { path: { id } } })),
    staleTime: Number.POSITIVE_INFINITY,
  });
  const [samples, setSamples] = useState<SiteUsage[]>([]);
  useLiveEvents<SiteUsage>(
    `/api/v1/web/sites/${encodeURIComponent(id)}/usage/stream`,
    ["usage"],
    (event) => setSamples((prev) => [...prev, event.data].slice(-usageKept)),
  );
  const all = samples.length > 0 ? samples : first.data ? [first.data] : [];
  return {
    latest: all.at(-1),
    samples: all,
    isPending: first.isPending && samples.length === 0,
    isError: first.isError && samples.length === 0,
  };
}

/** The share of one CPU a site used between two measurements. */
export function cpuShare(
  before: SiteUsage | undefined,
  after: SiteUsage | undefined,
): number | undefined {
  if (!before || !after) {
    return undefined;
  }
  const wall = (new Date(after.at).getTime() - new Date(before.at).getTime()) * 1e6;
  const used = after.cpuTime - before.cpuTime;
  return wall > 0 && used >= 0 ? used / wall : undefined;
}

/** Requests a minute between two measurements. */
export function requestRate(
  before: SiteUsage | undefined,
  after: SiteUsage | undefined,
): number | undefined {
  if (!before || !after) {
    return undefined;
  }
  const minutes = (new Date(after.at).getTime() - new Date(before.at).getTime()) / 60_000;
  const count = after.requests - before.requests;
  return minutes > 0 && count >= 0 ? count / minutes : undefined;
}

/** What each of an account's sites uses, next to the account's limits. */
export function useAccountUsage(account: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["web", "account-usage", account],
    queryFn: () => unwrap(api.GET("/api/v1/web/usage", { params: { query: { account } } })),
  });
}

/** A site's previews, kept current. */
export function usePreviews(site: string) {
  const kind = useWebKind(previewKind);
  const list = useResourceList(kind, { site });
  const previews = ((list.data?.items ?? []) as unknown as Preview[]).filter((p) => !p.deletedAt);
  return { kind, ...list, previews };
}

/** The DNS records a site needs, with what the world answers. */
export function useSiteDNS(id: string, enabled: boolean) {
  const api = useApi();
  return useQuery({
    queryKey: ["web", "dns", id],
    queryFn: () => unwrap(api.GET("/api/v1/web/sites/{id}/dns", { params: { path: { id } } })),
    enabled,
  });
}

export type LogSource = "app" | "php" | "access" | "deploy";

/** The latest lines of one of a site's logs. */
export function useSiteLogs(id: string, source: LogSource, grep: string, release?: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["web", "logs", id, source, grep, release ?? ""],
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/web/sites/{id}/logs", {
          params: {
            path: { id },
            query: {
              source,
              lines: 300,
              ...(grep ? { grep } : {}),
              ...(release ? { release } : {}),
            },
          },
        }),
      ),
  });
}

/** The line the site's runtime is on, in the catalog of lines. */
export function lineOf(lines: RuntimeLines | undefined, runtime: string, version: string) {
  return lines?.runtimes
    ?.find((r) => r.name === runtime)
    ?.lines?.find((l) => l.version === version);
}

/** The runtime a stack runs on, when it has one. */
export function runtimeOfStack(lines: RuntimeLines | undefined, stack: string): string | undefined {
  return lines?.stacks?.find((s) => s.stack === stack)?.runtime || undefined;
}

/** The site's main domain: the first that isn't only redirected. */
export function mainDomain(spec: SiteSpec): string | undefined {
  return (spec.domains ?? []).find((d) => !d.redirect)?.name ?? spec.domains?.[0]?.name;
}

/** Whether a site is deployed rather than edited in place. */
export function deploys(spec: SiteSpec): boolean {
  const type = spec.source?.type;
  return type === "git" || type === "upload" || type === "archive";
}

/** The newest release first, as the status lists them. */
export function releasesOf(status: SiteStatus | undefined): Release[] {
  return [...(status?.releases ?? [])].sort(
    (a, b) => Number(b.id.slice(1)) - Number(a.id.slice(1)),
  );
}
