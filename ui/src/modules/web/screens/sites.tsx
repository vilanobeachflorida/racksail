import { Link } from "@tanstack/react-router";
import { ChevronRight, Globe, Plus, Search } from "lucide-react";
import { useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import { Badge } from "@/design/components/ui/display";
import { Input } from "@/design/components/ui/input";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { mainDomain, type Site, useSites } from "../api";
import { m } from "../messages";
import { SiteState, StackBadge, withScreenMessages } from "../parts";

/** Staging sites come right after the site they copy. */
function ordered(sites: readonly Site[]): Site[] {
  const live = sites.filter((s) => !s.deletedAt);
  const staging = new Map<string, Site[]>();
  for (const s of live) {
    const of = s.spec.staging?.of;
    if (of) {
      staging.set(of, [...(staging.get(of) ?? []), s]);
    }
  }
  const out: Site[] = [];
  const placed = new Set<string>();
  for (const s of [...live].sort((a, b) => a.spec.name.localeCompare(b.spec.name))) {
    if (s.spec.staging?.of && live.some((p) => p.id === s.spec.staging?.of)) {
      continue;
    }
    out.push(s);
    placed.add(s.id);
    for (const copy of staging.get(s.id) ?? []) {
      out.push(copy);
      placed.add(copy.id);
    }
  }
  return [...out, ...live.filter((s) => !placed.has(s.id))];
}

function SiteRow({ site }: { site: Site }) {
  const intl = useIntl();
  const domain = mainDomain(site.spec);
  const staging = Boolean(site.spec.staging?.of);
  return (
    <li>
      <Link
        to={`/web/sites/${site.id}`}
        className="flex items-center gap-4 rounded-lg border border-border bg-card p-4 hover:bg-accent focus-visible:focus-ring"
      >
        <span className="flex min-w-0 flex-1 flex-col gap-1">
          <span className="flex flex-wrap items-center gap-2">
            <span className="truncate font-medium">{site.spec.name}</span>
            {staging ? (
              <Badge variant="info">{intl.formatMessage(m("web.sites.staging"))}</Badge>
            ) : null}
            {site.status?.legacy ? (
              <Badge variant="warning">{intl.formatMessage(m("web.sites.legacy"))}</Badge>
            ) : null}
          </span>
          <span className="truncate text-muted-foreground text-sm">
            {domain ?? site.status?.url ?? intl.formatMessage(m("web.sites.noDomain"))}
          </span>
        </span>
        <span className="hidden flex-col items-end gap-1 sm:flex">
          <StackBadge
            stack={site.spec.stack ?? "static"}
            {...(site.spec.framework ? { framework: site.spec.framework } : {})}
          />
          {site.status?.release ? (
            <span className="text-muted-foreground text-xs">
              {intl.formatMessage(m("web.sites.release"), { release: site.status.release })}
            </span>
          ) : null}
        </span>
        <SiteState site={site} />
        <ChevronRight
          className="size-4 shrink-0 text-muted-foreground rtl:rotate-180"
          aria-hidden="true"
        />
      </Link>
    </li>
  );
}

/** Every site the person can see, with the one thing most people come for: adding one. */
function Sites() {
  const intl = useIntl();
  const allowed = usePermission();
  const { sites, isPending, isError, error, refetch } = useSites();
  const [query, setQuery] = useState("");
  const shown = useMemo(() => {
    const q = query.trim().toLowerCase();
    const all = ordered(sites);
    if (!q) {
      return all;
    }
    return all.filter(
      (s) =>
        s.spec.name.toLowerCase().includes(q) ||
        (s.spec.domains ?? []).some((d) => d.name.includes(q)),
    );
  }, [sites, query]);
  const add = allowed("web.site.create") ? (
    <Button asChild>
      <Link to="/web/sites/new">
        <Plus aria-hidden="true" />
        {intl.formatMessage(m("web.sites.add"))}
      </Link>
    </Button>
  ) : null;
  return (
    <div className="mx-auto flex max-w-4xl flex-col gap-6">
      <header className="flex flex-wrap items-end justify-between gap-4">
        <div className="flex flex-col gap-1">
          <h1 className="font-semibold text-2xl">{intl.formatMessage(m("web.sites.title"))}</h1>
          <p className="text-muted-foreground">{intl.formatMessage(m("web.sites.description"))}</p>
        </div>
        {sites.length > 0 ? add : null}
      </header>
      {isPending ? (
        <div className="flex flex-col gap-2">
          <Skeleton className="h-20 w-full" />
          <Skeleton className="h-20 w-full" />
        </div>
      ) : isError ? (
        <ErrorState
          title={intl.formatMessage(m("web.sites.failed"))}
          error={error}
          onRetry={() => void refetch()}
        />
      ) : sites.length === 0 ? (
        <EmptyState
          icon={Globe}
          title={intl.formatMessage(m("web.sites.empty"))}
          description={intl.formatMessage(m("web.sites.emptyHelp"))}
          action={add}
        />
      ) : (
        <>
          {sites.length > 6 ? (
            <div className="relative">
              <Search
                className="pointer-events-none absolute start-3 top-1/2 size-4 -translate-y-1/2 text-muted-foreground"
                aria-hidden="true"
              />
              <Input
                type="search"
                className="ps-9"
                value={query}
                onChange={(e) => setQuery(e.target.value)}
                placeholder={intl.formatMessage(m("web.sites.search"))}
                aria-label={intl.formatMessage(m("web.sites.search"))}
              />
            </div>
          ) : null}
          {shown.length === 0 ? (
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("web.sites.noMatch"), { query })}
            </p>
          ) : (
            <ul className="flex flex-col gap-2">
              {shown.map((s) => (
                <SiteRow key={s.id} site={s} />
              ))}
            </ul>
          )}
        </>
      )}
    </div>
  );
}

export default withScreenMessages(Sites);
