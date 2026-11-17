import { Link } from "@tanstack/react-router";
import { Activity, Gauge, GitCompare, Lightbulb, SlidersHorizontal } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { useResourceList } from "@/app/screens/resources/queries";
import { Card, CardDescription, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState, StatTile } from "@/design/components/ui/states";
import { useFormat } from "@/lib/format";
import {
  type ComparisonSpec,
  type ComparisonStatus,
  type Defaults,
  partsOf,
  paths,
  useDefaults,
  usePerformanceKinds,
  useSuggestions,
} from "./api";
import { PerformanceMessages } from "./catalog";
import { comparisonTitle, m, SuggestionCard, VerdictBadge } from "./parts";

/** The module's first screen: what matters now, recent changes and the measured defaults. */
function Overview() {
  const intl = useIntl();
  const allowed = usePermission();
  const suggestions = useSuggestions();
  const defaults = useDefaults(allowed("performance.profile.read"));
  const list = suggestions.data ?? [];
  const high = list.filter((s) => s.severity === "high").length;
  return (
    <div className="mx-auto flex max-w-5xl flex-col gap-8">
      <header className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">
          {intl.formatMessage(m("performance.overview.title"))}
        </h1>
        <p className="text-muted-foreground">
          {intl.formatMessage(m("performance.overview.description"))}
        </p>
      </header>

      <section aria-labelledby="performance-now" className="flex flex-col gap-3">
        <div className="flex flex-wrap items-baseline justify-between gap-2">
          <h2 id="performance-now" className="font-semibold text-lg">
            {intl.formatMessage(m("performance.overview.suggestions"))}
          </h2>
          <Link to={paths.suggestions} className="text-primary text-sm hover:underline">
            {intl.formatMessage(m("performance.overview.allSuggestions"), { count: list.length })}
          </Link>
        </div>
        {suggestions.isPending ? (
          <Skeleton className="h-40 w-full" />
        ) : suggestions.isError ? (
          <ErrorState
            title={intl.formatMessage(m("performance.suggestions.loadFailed"))}
            error={suggestions.error}
            onRetry={() => void suggestions.refetch()}
          />
        ) : list.length === 0 ? (
          <EmptyState
            icon={Lightbulb}
            title={intl.formatMessage(m("performance.suggestions.none"))}
            description={intl.formatMessage(m("performance.suggestions.noneHelp"))}
          />
        ) : (
          <>
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("performance.overview.counts"), { count: list.length, high })}
            </p>
            <ul className="flex flex-col gap-3">
              {list.slice(0, 3).map((s) => (
                <li key={s.id}>
                  <SuggestionCard suggestion={s} showTarget />
                </li>
              ))}
            </ul>
          </>
        )}
      </section>

      <RecentChanges />

      {defaults.data ? <MeasuredDefaults defaults={defaults.data} /> : null}

      <nav
        aria-label={intl.formatMessage(m("performance.overview.more"))}
        className="grid gap-3 sm:grid-cols-2"
      >
        <Link to={paths.presets} className="focus-visible:focus-ring rounded-lg">
          <Card className="h-full">
            <CardHeader>
              <CardTitle className="flex items-center gap-2 text-base">
                <SlidersHorizontal className="size-4" aria-hidden="true" />
                {intl.formatMessage(m("performance.overview.presets"))}
              </CardTitle>
              <CardDescription>
                {intl.formatMessage(m("performance.overview.presetsHelp"))}
              </CardDescription>
            </CardHeader>
          </Card>
        </Link>
        <Link to={paths.capacity} className="focus-visible:focus-ring rounded-lg">
          <Card className="h-full">
            <CardHeader>
              <CardTitle className="flex items-center gap-2 text-base">
                <Activity className="size-4" aria-hidden="true" />
                {intl.formatMessage(m("performance.overview.capacity"))}
              </CardTitle>
              <CardDescription>
                {intl.formatMessage(m("performance.overview.capacityHelp"))}
              </CardDescription>
            </CardHeader>
          </Card>
        </Link>
      </nav>
    </div>
  );
}

/** The latest changes measured before and after, newest first. */
function RecentChanges() {
  const intl = useIntl();
  const format = useFormat();
  const kinds = usePerformanceKinds();
  // The same list as the comparisons screen's, which it then shows at once.
  const comparisons = useResourceList(kinds.comparison);
  const items = (comparisons.data?.items ?? [])
    .filter((c) => !c.deletedAt)
    .sort((a, b) => (b.createdAt ?? "").localeCompare(a.createdAt ?? ""))
    .slice(0, 5);
  return (
    <section aria-labelledby="performance-changes" className="flex flex-col gap-3">
      <div className="flex flex-wrap items-baseline justify-between gap-2">
        <h2 id="performance-changes" className="font-semibold text-lg">
          {intl.formatMessage(m("performance.overview.changes"))}
        </h2>
        <Link to={paths.comparisons} className="text-primary text-sm hover:underline">
          {intl.formatMessage(m("performance.overview.allChanges"))}
        </Link>
      </div>
      {kinds.isPending || comparisons.isPending ? (
        <Skeleton className="h-24 w-full" />
      ) : comparisons.isError ? (
        <ErrorState
          title={intl.formatMessage(m("performance.comparisons.loadFailed"))}
          error={comparisons.error}
          onRetry={() => void comparisons.refetch()}
        />
      ) : items.length === 0 ? (
        <EmptyState
          icon={GitCompare}
          title={intl.formatMessage(m("performance.comparisons.none"))}
          description={intl.formatMessage(m("performance.comparisons.noneHelp"))}
        />
      ) : (
        <ul className="flex flex-col divide-y divide-border rounded-lg border border-border">
          {items.map((c) => {
            const { spec, status } = partsOf<ComparisonSpec, ComparisonStatus>(c);
            return (
              <li key={c.id} className="flex flex-wrap items-center justify-between gap-2 p-3">
                <span className="flex min-w-0 flex-col">
                  <Link to={paths.comparison(c.id)} className="font-medium hover:underline">
                    {comparisonTitle(intl, spec)}
                  </Link>
                  <span className="text-muted-foreground text-xs">
                    {c.createdAt ? format.relative(new Date(c.createdAt)) : null}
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
      )}
    </section>
  );
}

/** What the server was measured to have room for, which new sites and servers get. */
function MeasuredDefaults({ defaults: d }: { defaults: Defaults }) {
  const intl = useIntl();
  const format = useFormat();
  return (
    <section aria-labelledby="performance-defaults" className="flex flex-col gap-3">
      <div className="flex flex-col gap-1">
        <h2 id="performance-defaults" className="flex items-center gap-2 font-semibold text-lg">
          <Gauge className="size-4" aria-hidden="true" />
          {intl.formatMessage(m("performance.defaults.title"))}
        </h2>
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("performance.defaults.from"), {
            memory: format.bytes(d.memoryMB * 1024 * 1024, { binary: true }),
            cpus: d.cpus,
            sites: d.phpSites,
            servers: d.sqlServers,
            request: format.number(d.requestMB),
            measured: d.measured ? "yes" : "no",
          })}
        </p>
      </div>
      <div className="grid gap-3 sm:grid-cols-3">
        <StatTile
          label={intl.formatMessage(m("performance.defaults.workers"))}
          value={format.number(d.workers)}
        />
        <StatTile
          label={intl.formatMessage(m("performance.defaults.opcache"))}
          value={format.bytes(d.opcacheMB * 1024 * 1024, { binary: true })}
        />
        <StatTile
          label={intl.formatMessage(m("performance.defaults.database"))}
          value={format.bytes(d.databaseMemoryMB * 1024 * 1024, { binary: true })}
        />
        <StatTile
          label={intl.formatMessage(m("performance.defaults.connections"))}
          value={format.number(d.databaseConnections)}
        />
        <StatTile
          label={intl.formatMessage(m("performance.defaults.cache"))}
          value={format.bytes(d.cacheMemoryMB * 1024 * 1024, { binary: true })}
        />
        <StatTile
          label={intl.formatMessage(m("performance.defaults.budget"))}
          value={format.bytes(d.phpBudgetMB * 1024 * 1024, { binary: true })}
        />
      </div>
    </section>
  );
}

export default function PerformanceOverview() {
  return (
    <PerformanceMessages>
      <Overview />
    </PerformanceMessages>
  );
}
