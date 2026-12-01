import { useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Gauge, Image, Layers, RefreshCw, Zap } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { createResource } from "@/app/screens/resources/api";
import { type Resource, resourcePath } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import { When } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState, StatTile } from "@/design/components/ui/states";
import { toast } from "@/design/components/ui/toaster";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { useFormat } from "@/lib/format";
import type { ResourceContext } from "@/modules/types";
import {
  addObjectCache,
  type ComparisonSpec,
  type ComparisonStatus,
  type ImageOptimizationStatus,
  kindNames,
  measureTarget,
  type ObjectCacheSpec,
  type ObjectCacheStatus,
  optimizeImages,
  partsOf,
  paths,
  type TargetPerformance,
  turnOnPageCache,
  usePerformanceKinds,
  useTarget,
} from "./api";
import { PerformanceMessages } from "./catalog";
import { MetricChart } from "./charts";
import {
  comparisonTitle,
  FindingsState,
  formatMetric,
  m,
  metricName,
  SlowRequests,
  SuggestionCard,
  useChange,
  VerdictBadge,
} from "./parts";

/** The spans of measurements the tab shows, in hours. */
const spans = [1, 24, 168] as const;

/** What each chart of a site shows; the lists stay the same between renders. */
const siteCharts = [
  { id: "time", metrics: ["app.time.p50", "app.time.p95"] },
  { id: "rpm", metrics: ["app.rpm"] },
  { id: "workers", metrics: ["php.workers.active", "php.workers.peak", "php.workers.limit"] },
  { id: "hits", metrics: ["opcache.hit_rate", "page.hit_rate"] },
] as const;

/** What each chart of a database server shows. */
const serverCharts = [
  { id: "qps", metrics: ["db.qps"] },
  { id: "connections", metrics: ["db.connections", "db.connections.peak", "db.connections.limit"] },
  { id: "hits", metrics: ["db.buffer.hit_rate", "cache.hit_rate"] },
  { id: "memory", metrics: ["cache.memory.used", "cache.memory.limit"] },
] as const;

/** The numbers at the top of the tab, the latest of each. */
const siteTiles = [
  "app.time.p95",
  "app.rpm",
  "php.workers.active",
  "opcache.hit_rate",
  "page.hit_rate",
];
const serverTiles = [
  "db.qps",
  "db.connections",
  "db.buffer.hit_rate",
  "db.tmp_disk_rate",
  "cache.hit_rate",
];

/**
 * How a site or a database server performs: how its last measurement
 * went, its numbers over time, what the rules suggest and its slowest
 * pages, the one-click caches and image optimization for a PHP site, and
 * the changes measured on it.
 */
function TargetTab({ resource }: ResourceContext) {
  const intl = useIntl();
  const api = useApi();
  const queryClient = useQueryClient();
  const [hours, setHours] = useState<number>(24);
  const target = useTarget(resource.id, hours);
  const [measuring, setMeasuring] = useState(false);
  const site = resource.kind === kindNames.site;
  const measure = () => {
    setMeasuring(true);
    measureTarget(api, resource.id)
      .then(() => queryClient.invalidateQueries({ queryKey: ["performance", "measured"] }))
      .catch((error: unknown) => toast.error(errorMessage(intl, error)))
      .finally(() => setMeasuring(false));
  };
  if (target.isPending) {
    return <Skeleton className="h-64 w-full" />;
  }
  if (target.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("performance.target.loadFailed"))}
        error={target.error}
        onRetry={() => void target.refetch()}
      />
    );
  }
  const data = target.data;
  const suggestions = data.findings.suggestions ?? [];
  const slow = data.findings.slowRequests ?? [];
  return (
    <div className="flex flex-col gap-6">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <FindingsState findings={data.findings} />
        <div className="flex flex-wrap items-center gap-2">
          <fieldset className="flex gap-1">
            <legend className="sr-only">{intl.formatMessage(m("performance.target.span"))}</legend>
            {spans.map((h) => (
              <Button
                key={h}
                size="sm"
                variant={h === hours ? "secondary" : "ghost"}
                aria-pressed={h === hours}
                onClick={() => setHours(h)}
              >
                {intl.formatMessage(m("performance.target.hours"), { hours: h })}
              </Button>
            ))}
          </fieldset>
          <Button size="sm" variant="outline" busy={measuring} onClick={measure}>
            <RefreshCw aria-hidden="true" />
            {intl.formatMessage(m("performance.target.measure"))}
          </Button>
        </div>
      </div>

      <Tiles data={data} names={site ? siteTiles : serverTiles} />

      <section aria-labelledby="target-suggestions" className="flex flex-col gap-3">
        <h2 id="target-suggestions" className="font-semibold text-lg">
          {intl.formatMessage(m("performance.target.suggestions"))}
        </h2>
        {suggestions.length === 0 ? (
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("performance.target.noSuggestions"))}
          </p>
        ) : (
          <ul className="flex flex-col gap-3">
            {suggestions.map((s) => (
              <li key={s.id}>
                <SuggestionCard suggestion={s} />
              </li>
            ))}
          </ul>
        )}
      </section>

      {site ? <OneClick resource={resource} /> : null}

      <section aria-labelledby="target-charts" className="flex flex-col gap-4">
        <h2 id="target-charts" className="font-semibold text-lg">
          {intl.formatMessage(m("performance.target.measurements"))}
        </h2>
        {(data.points ?? []).length < 2 ? (
          <EmptyState
            icon={Gauge}
            title={intl.formatMessage(m("performance.target.noPoints"))}
            description={intl.formatMessage(m("performance.target.noPointsHelp"))}
          />
        ) : (
          (site ? siteCharts : serverCharts).map((c) => (
            <MetricChart
              key={c.id}
              title={intl.formatMessage(m("performance.chart"), { chart: c.id })}
              data={data}
              metrics={c.metrics}
            />
          ))
        )}
      </section>

      {site && slow.length > 0 ? (
        <section aria-labelledby="target-slow" className="flex flex-col gap-3">
          <h2 id="target-slow" className="font-semibold text-lg">
            {intl.formatMessage(m("performance.target.slow"))}
          </h2>
          <SlowRequests digests={slow} />
        </section>
      ) : null}

      <Changes target={resource.id} />
      <ProfileLink data={data} resource={resource} />
    </div>
  );
}

/** The latest of the numbers that matter most for the target, those it has. */
function Tiles({ data, names }: { data: TargetPerformance; names: readonly string[] }) {
  const intl = useIntl();
  const format = useFormat();
  const points = data.points ?? [];
  const latest = (name: string) => {
    for (let i = points.length - 1; i >= 0; i--) {
      const v = points[i]?.values[name];
      if (v !== undefined) {
        return v;
      }
    }
    return undefined;
  };
  const tiles = names
    .map((name) => ({
      name,
      info: data.metrics?.find((i) => i.name === name),
      value: latest(name),
    }))
    .filter((t) => t.info !== undefined && t.value !== undefined);
  if (tiles.length === 0) {
    return null;
  }
  return (
    <div className="grid gap-3 sm:grid-cols-3 lg:grid-cols-5">
      {tiles.map((t) => (
        <StatTile
          key={t.name}
          label={metricName(intl, t.name)}
          value={formatMetric(intl, format, t.info?.unit ?? "count", t.value ?? 0)}
        />
      ))}
    </div>
  );
}

/** The site's page cache, object cache and image optimization, each turned on in one click. */
function OneClick({ resource }: { resource: Resource }) {
  const intl = useIntl();
  const api = useApi();
  const format = useFormat();
  const allowed = usePermission();
  const kinds = usePerformanceKinds();
  const caches = useResourceList(kinds.objectCache, { site: resource.id });
  const images = useResourceList(kinds.images, { site: resource.id });
  const change = useChange();
  const spec = (resource.spec ?? {}) as {
    name?: string;
    stack?: string;
    rules?: { cache?: { enabled?: boolean } };
  };
  if (spec.stack !== "php") {
    return null;
  }
  const name = spec.name ?? resource.id;
  const pageCache = spec.rules?.cache?.enabled === true;
  const cache = (caches.data?.items ?? []).find((r) => !r.deletedAt);
  const optimizer = (images.data?.items ?? []).find((r) => !r.deletedAt);
  const cacheParts = cache ? partsOf<ObjectCacheSpec, ObjectCacheStatus>(cache) : undefined;
  const imageStatus = optimizer
    ? partsOf<unknown, ImageOptimizationStatus>(optimizer).status
    : undefined;
  return (
    <section aria-labelledby="target-one-click" className="flex flex-col gap-3">
      <h2 id="target-one-click" className="font-semibold text-lg">
        {intl.formatMessage(m("performance.oneClick.title"))}
      </h2>
      <div className="grid gap-3 md:grid-cols-3">
        <Card>
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-base">
              <Layers className="size-4" aria-hidden="true" />
              {intl.formatMessage(m("performance.oneClick.pageCache"))}
            </CardTitle>
            <CardDescription>
              {intl.formatMessage(
                m(
                  pageCache
                    ? "performance.oneClick.pageCacheOn"
                    : "performance.oneClick.pageCacheHelp",
                ),
              )}
            </CardDescription>
          </CardHeader>
          {!pageCache && allowed("web.site.update") ? (
            <CardContent>
              <Button
                aria-haspopup="dialog"
                size="sm"
                variant="outline"
                onClick={() =>
                  change.start(
                    intl.formatMessage(m("performance.oneClick.pageCacheTitle"), { site: name }),
                    intl.formatMessage(m("performance.oneClick.measured")),
                    { send: (options) => turnOnPageCache(api, resource.id, options) },
                  )
                }
              >
                {intl.formatMessage(m("performance.oneClick.turnOn"))}
              </Button>
            </CardContent>
          ) : null}
        </Card>
        <Card>
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-base">
              <Zap className="size-4" aria-hidden="true" />
              {intl.formatMessage(m("performance.oneClick.objectCache"))}
            </CardTitle>
            <CardDescription>
              {cacheParts
                ? intl.formatMessage(m("performance.oneClick.objectCacheOn"), {
                    engine: cacheParts.spec.engine ?? "valkey",
                    memory: format.bytes((cacheParts.spec.memoryMB ?? 0) * 1024 * 1024, {
                      binary: true,
                    }),
                    measured: cacheParts.status.hitRate !== undefined ? "yes" : "no",
                    hit: format.percent((cacheParts.status.hitRate ?? 0) / 100, 1),
                  })
                : intl.formatMessage(m("performance.oneClick.objectCacheHelp"))}
            </CardDescription>
          </CardHeader>
          {!cache && !caches.isPending && allowed("performance.object_cache.create") ? (
            <CardContent>
              <Button
                aria-haspopup="dialog"
                size="sm"
                variant="outline"
                onClick={() =>
                  change.start(
                    intl.formatMessage(m("performance.oneClick.objectCacheTitle"), { site: name }),
                    intl.formatMessage(m("performance.oneClick.measured")),
                    { send: (options) => addObjectCache(api, resource.id, {}, options) },
                  )
                }
              >
                {intl.formatMessage(m("performance.oneClick.add"))}
              </Button>
            </CardContent>
          ) : null}
        </Card>
        <Card>
          <CardHeader>
            <CardTitle className="flex items-center gap-2 text-base">
              <Image className="size-4" aria-hidden="true" />
              {intl.formatMessage(m("performance.oneClick.images"))}
            </CardTitle>
            <CardDescription>
              {imageStatus?.last
                ? intl.formatMessage(m("performance.oneClick.imagesSaved"), {
                    saved: format.bytes(imageStatus.savedBytes ?? 0),
                    runs: imageStatus.runs ?? 0,
                  })
                : intl.formatMessage(m("performance.oneClick.imagesHelp"))}
            </CardDescription>
          </CardHeader>
          {!images.isPending &&
          allowed(
            optimizer
              ? "performance.image_optimization.run"
              : "performance.image_optimization.create",
          ) ? (
            <CardContent>
              <Button
                aria-haspopup="dialog"
                size="sm"
                variant="outline"
                onClick={() =>
                  change.start(
                    intl.formatMessage(m("performance.oneClick.imagesTitle"), { site: name }),
                    intl.formatMessage(m("performance.oneClick.imagesLossless")),
                    { send: (options) => optimizeImages(api, resource.id, {}, options) },
                  )
                }
              >
                {intl.formatMessage(m("performance.oneClick.optimize"))}
              </Button>
            </CardContent>
          ) : null}
        </Card>
      </div>
      {change.dialog}
    </section>
  );
}

/** The latest changes measured on the target. */
function Changes({ target }: { target: string }) {
  const intl = useIntl();
  const kinds = usePerformanceKinds();
  const list = useResourceList(kinds.comparison, { target });
  const items = (list.data?.items ?? [])
    .filter((r) => !r.deletedAt)
    .sort((a, b) => (b.createdAt ?? "").localeCompare(a.createdAt ?? ""))
    .slice(0, 5);
  if (items.length === 0) {
    return null;
  }
  return (
    <section aria-labelledby="target-changes" className="flex flex-col gap-3">
      <h2 id="target-changes" className="font-semibold text-lg">
        {intl.formatMessage(m("performance.target.changes"))}
      </h2>
      <ul className="flex flex-col divide-y divide-border rounded-lg border border-border">
        {items.map((r) => {
          const { spec, status } = partsOf<ComparisonSpec, ComparisonStatus>(r);
          return (
            <li key={r.id} className="flex flex-wrap items-center justify-between gap-2 p-3">
              <span className="flex min-w-0 flex-col">
                <Link to={paths.comparison(r.id)} className="font-medium hover:underline">
                  {comparisonTitle(intl, spec)}
                </Link>
                <span className="text-muted-foreground text-xs">
                  <When time={status.started ?? r.createdAt} />
                </span>
              </span>
              <VerdictBadge
                {...(status.verdict ? { verdict: status.verdict } : {})}
                rolledBack={Boolean(spec.rolledBack)}
              />
            </li>
          );
        })}
      </ul>
    </section>
  );
}

/** Where the target's performance profile is, or adding one, which holds auto-tune and rollback. */
function ProfileLink({ data, resource }: { data: TargetPerformance; resource: Resource }) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const kinds = usePerformanceKinds();
  const change = useChange();
  const kind = kinds.profile;
  if (!kind) {
    return null;
  }
  if (data.profile) {
    return (
      <p className="text-sm">
        <Link to={resourcePath(kind, data.profile)} className="text-primary hover:underline">
          {intl.formatMessage(m("performance.target.profile"))}
        </Link>
      </p>
    );
  }
  if (!allowed("performance.profile.create")) {
    return null;
  }
  return (
    <div className="flex flex-wrap items-center justify-between gap-3 rounded-lg border border-border p-3">
      <p className="text-muted-foreground text-sm">
        {intl.formatMessage(m("performance.target.profileHelp"))}
      </p>
      <Button
        aria-haspopup="dialog"
        size="sm"
        variant="outline"
        onClick={() =>
          change.start(
            intl.formatMessage(m("performance.target.profileTitle"), { name: data.name }),
            undefined,
            {
              send: (options) =>
                createResource(
                  api,
                  kind,
                  { spec: { target: resource.id }, scope: resource.scope },
                  options,
                ),
            },
          )
        }
      >
        {intl.formatMessage(m("performance.target.addProfile"))}
      </Button>
      {change.dialog}
    </div>
  );
}

export default function PerformanceTab(props: ResourceContext) {
  return (
    <PerformanceMessages>
      <TargetTab {...props} />
    </PerformanceMessages>
  );
}
