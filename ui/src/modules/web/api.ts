import { useQuery } from "@tanstack/react-query";
import { useMemo } from "react";
import { type Kind, type Resource, useKinds } from "@/app/screens/resources/kinds";
import { useResource, useResourceList } from "@/app/screens/resources/queries";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";

export type Site = Schemas["WebSite"];
export type SiteSpec = Schemas["WebSiteSpec"];
export type SiteStatus = Schemas["WebSiteStatus"];
export type Release = Schemas["WebRelease"];
export type DomainStatus = Schemas["WebDomainStatus"];
export type RuntimeLines = Schemas["WebRuntimeLines"];
export type RuntimeInfo = Schemas["WebRuntimeInfo"];
export type Preset = Schemas["WebPreset"];
export type LogLine = Schemas["WebLogLine"];
export type Stack = NonNullable<SiteSpec["stack"]>;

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

/** What a site uses now: memory, CPU, requests and disk. */
export function useSiteUsage(id: string) {
  const api = useApi();
  return useQuery({
    queryKey: ["web", "usage", id],
    queryFn: () => unwrap(api.GET("/api/v1/web/sites/{id}/usage", { params: { path: { id } } })),
    refetchInterval: 30_000,
  });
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
  return spec.source?.type === "git" || spec.source?.type === "upload";
}

/** The newest release first, as the status lists them. */
export function releasesOf(status: SiteStatus | undefined): Release[] {
  return [...(status?.releases ?? [])].sort(
    (a, b) => Number(b.id.slice(1)) - Number(a.id.slice(1)),
  );
}
