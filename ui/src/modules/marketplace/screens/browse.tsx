import { Link, useSearch } from "@tanstack/react-router";
import { Library, PackageCheck, Search, Store } from "lucide-react";
import { type ReactNode, useId, useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import { Checkbox } from "@/design/components/ui/choice";
import { Label } from "@/design/components/ui/field";
import { Input } from "@/design/components/ui/input";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { cn } from "@/lib/utils";
import { itemKinds, type ListedItem, paths, useItems } from "../api";
import { withMarketplaceMessages } from "../catalog";
import { m } from "../messages";
import {
  FlagBadges,
  ItemIcon,
  KindBadge,
  LicenseLabel,
  selector,
  ToggleGroup,
  TrustBadge,
} from "../parts";

/** What the browse screen narrows the catalogs down to. */
export interface Filters {
  q: string;
  kind: string;
  category: string;
  catalog: string;
}

/** The items that match the filters, featured first, as the catalogs list them. */
export function matching(items: readonly ListedItem[], f: Filters): ListedItem[] {
  const words = f.q.trim().toLowerCase().split(/\s+/).filter(Boolean);
  return items.filter((it) => {
    if (f.kind && it.kind !== f.kind) {
      return false;
    }
    if (f.category && !(it.categories ?? []).includes(f.category)) {
      return false;
    }
    if (f.catalog && it.catalog !== f.catalog && it.catalogName !== f.catalog) {
      return false;
    }
    const text =
      `${it.id} ${it.name} ${it.summary} ${(it.categories ?? []).join(" ")}`.toLowerCase();
    return words.every((w) => text.includes(w));
  });
}

/** One item in the grid, leading to its description. */
export function ItemCard({ item }: { item: ListedItem }) {
  const intl = useIntl();
  return (
    <li>
      <Link
        to={paths.item(item.catalog, item.id)}
        className="flex h-full flex-col gap-3 rounded-lg border border-border bg-card p-4 transition-colors hover:bg-accent focus-visible:focus-ring"
      >
        <span className="flex items-start gap-3">
          <ItemIcon catalog={item.catalog} item={item.id} hasIcon={Boolean(item.icon)} />
          <span className="flex min-w-0 flex-col gap-0.5">
            <span className="truncate font-medium">{item.name}</span>
            <span className="text-muted-foreground text-xs">
              {intl.formatMessage(m("marketplace.browse.version"), { version: item.version })}
            </span>
          </span>
        </span>
        <span className="line-clamp-2 text-muted-foreground text-sm">{item.summary}</span>
        <span className="mt-auto flex flex-wrap gap-1.5">
          <KindBadge kind={item.kind} />
          <LicenseLabel licenseClass={item.licenseClass} quiet />
          <TrustBadge official={item.official} catalogTitle={item.catalogTitle} quiet />
          <FlagBadges broken={item.broken} unmaintained={item.unmaintained} />
        </span>
      </Link>
    </li>
  );
}

function Grid({ items }: { items: readonly ListedItem[] }) {
  return (
    <ul className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
      {items.map((it) => (
        <ItemCard key={`${it.catalog}/${it.id}`} item={it} />
      ))}
    </ul>
  );
}

/** A choice of the browse screen's filters, as a toggle button. */
function Choice({
  pressed,
  onClick,
  children,
}: {
  pressed: boolean;
  onClick: () => void;
  children: ReactNode;
}) {
  return (
    <Button
      type="button"
      size="sm"
      variant={pressed ? "secondary" : "ghost"}
      aria-pressed={pressed}
      onClick={onClick}
      className={cn(pressed && "font-semibold")}
    >
      {children}
    </Button>
  );
}

/**
 * The marketplace's first screen: what the catalogs offer, featured items
 * first, with search, kinds and categories to narrow it down. Broken and
 * unmaintained items are left out unless asked for.
 */
function Browse() {
  const intl = useIntl();
  const allowed = usePermission();
  const search = useSearch({ strict: false }) as Partial<Filters>;
  const asked: Filters = {
    q: search.q ?? "",
    kind: search.kind ?? "",
    category: search.category ?? "",
    catalog: search.catalog ?? "",
  };
  const [filters, setFilters] = useState<Filters>(asked);
  // A link or command that names other filters, followed while the screen
  // is open, starts from those.
  const askedKey = JSON.stringify(asked);
  const [seen, setSeen] = useState(askedKey);
  if (seen !== askedKey) {
    setSeen(askedKey);
    setFilters(asked);
  }
  const [hidden, setHidden] = useState(false);
  const items = useItems(hidden);
  const searchId = useId();
  const hiddenId = useId();
  const all = items.data ?? [];
  const shown = useMemo(() => matching(all, filters), [all, filters]);
  const kinds = useMemo(() => itemKinds.filter((k) => all.some((it) => it.kind === k)), [all]);
  const categories = useMemo(() => {
    const inKind = all.filter((it) => !filters.kind || it.kind === filters.kind);
    return [...new Set(inKind.flatMap((it) => it.categories ?? []))].sort();
  }, [all, filters.kind]);
  const narrowed =
    filters.q !== "" || filters.kind !== "" || filters.category !== "" || filters.catalog !== "";
  const featured = narrowed ? [] : shown.filter((it) => it.featured);
  const rest = featured.length > 0 ? shown.filter((it) => !it.featured) : shown;
  const set = (change: Partial<Filters>) => setFilters((f) => ({ ...f, ...change }));

  return (
    <div className="mx-auto flex max-w-6xl flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex min-w-0 flex-col gap-1">
          <h1 className="font-semibold text-2xl">
            {intl.formatMessage(m("marketplace.browse.title"))}
          </h1>
          <p className="text-muted-foreground">
            {intl.formatMessage(m("marketplace.browse.description"))}
          </p>
        </div>
        <div className="flex flex-wrap gap-2">
          <Button asChild variant="outline">
            <Link to={paths.installed}>
              <PackageCheck aria-hidden="true" />
              {intl.formatMessage(m("marketplace.browse.installed"))}
            </Link>
          </Button>
          {allowed("core.catalog.read") ? (
            <Button asChild variant="outline">
              <Link to={paths.catalogs}>
                <Library aria-hidden="true" />
                {intl.formatMessage(m("marketplace.browse.catalogs"))}
              </Link>
            </Button>
          ) : null}
        </div>
      </header>

      <div className="flex flex-col gap-3">
        <div className="relative max-w-xl">
          <Label htmlFor={searchId} className="sr-only">
            {intl.formatMessage(m("marketplace.browse.search"))}
          </Label>
          <Search
            className="pointer-events-none absolute start-3 top-1/2 size-4 -translate-y-1/2 text-muted-foreground"
            aria-hidden="true"
          />
          <Input
            id={searchId}
            type="search"
            className="ps-9"
            value={filters.q}
            placeholder={intl.formatMessage(m("marketplace.browse.searchPlaceholder"))}
            onChange={(e) => set({ q: e.target.value })}
          />
        </div>
        {kinds.length > 1 ? (
          <ToggleGroup label={intl.formatMessage(m("marketplace.browse.kinds"))}>
            <Choice pressed={filters.kind === ""} onClick={() => set({ kind: "", category: "" })}>
              {intl.formatMessage(m("marketplace.browse.allKinds"))}
            </Choice>
            {kinds.map((k) => (
              <Choice
                key={k}
                pressed={filters.kind === k}
                onClick={() => set({ kind: k, category: "" })}
              >
                {intl.formatMessage(m("marketplace.kinds"), { kind: selector(k) })}
              </Choice>
            ))}
          </ToggleGroup>
        ) : null}
        {categories.length > 1 ? (
          <ToggleGroup label={intl.formatMessage(m("marketplace.browse.categories"))}>
            <Choice pressed={filters.category === ""} onClick={() => set({ category: "" })}>
              {intl.formatMessage(m("marketplace.browse.allCategories"))}
            </Choice>
            {categories.map((c) => (
              <Choice key={c} pressed={filters.category === c} onClick={() => set({ category: c })}>
                {c}
              </Choice>
            ))}
          </ToggleGroup>
        ) : null}
        <div className="flex items-center gap-2">
          <Checkbox id={hiddenId} checked={hidden} onCheckedChange={(v) => setHidden(v === true)} />
          <Label htmlFor={hiddenId}>{intl.formatMessage(m("marketplace.browse.hidden"))}</Label>
        </div>
      </div>

      {items.isPending ? (
        <ul className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3" aria-busy="true">
          {["a", "b", "c", "d", "e", "f"].map((k) => (
            <li key={k}>
              <Skeleton className="h-36 w-full" />
            </li>
          ))}
        </ul>
      ) : items.isError ? (
        <ErrorState
          title={intl.formatMessage(m("marketplace.browse.failed"))}
          error={items.error}
          onRetry={() => void items.refetch()}
        />
      ) : all.length === 0 ? (
        <EmptyState
          icon={Store}
          title={intl.formatMessage(m("marketplace.browse.empty"))}
          description={intl.formatMessage(m("marketplace.browse.emptyHelp"))}
          {...(allowed("core.catalog.read")
            ? {
                action: (
                  <Button asChild>
                    <Link to={paths.catalogs}>
                      {intl.formatMessage(m("marketplace.browse.openCatalogs"))}
                    </Link>
                  </Button>
                ),
              }
            : {})}
        />
      ) : shown.length === 0 ? (
        <EmptyState
          icon={Search}
          title={intl.formatMessage(m("marketplace.browse.noMatch"))}
          description={intl.formatMessage(m("marketplace.browse.noMatchHelp"))}
          action={
            <Button
              variant="outline"
              onClick={() => setFilters({ q: "", kind: "", category: "", catalog: "" })}
            >
              {intl.formatMessage(m("marketplace.browse.clear"))}
            </Button>
          }
        />
      ) : (
        <>
          {featured.length > 0 ? (
            <section aria-labelledby="marketplace-featured" className="flex flex-col gap-3">
              <h2 id="marketplace-featured" className="font-semibold text-lg">
                {intl.formatMessage(m("marketplace.browse.featured"))}
              </h2>
              <Grid items={featured} />
            </section>
          ) : null}
          {rest.length > 0 ? (
            <section aria-labelledby="marketplace-all" className="flex flex-col gap-3">
              <h2 id="marketplace-all" className="font-semibold text-lg">
                {intl.formatMessage(
                  m(featured.length > 0 ? "marketplace.browse.more" : "marketplace.browse.count"),
                  {
                    count: rest.length,
                  },
                )}
              </h2>
              <Grid items={rest} />
            </section>
          ) : null}
        </>
      )}
    </div>
  );
}

export default withMarketplaceMessages(Browse);
