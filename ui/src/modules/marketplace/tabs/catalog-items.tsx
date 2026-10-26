import { Store } from "lucide-react";
import { useIntl } from "react-intl";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import type { ResourceContext } from "../../types";
import { useItems } from "../api";
import { withMarketplaceMessages } from "../catalog";
import { m } from "../messages";
import { ItemCard } from "../screens/browse";

/** What a catalog offers, broken and unmaintained items too, on the catalog's own screen. */
function CatalogItems({ resource }: ResourceContext) {
  const intl = useIntl();
  const items = useItems(true);
  if (items.isPending) {
    return <Skeleton className="h-32 w-full" />;
  }
  if (items.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("marketplace.browse.failed"))}
        error={items.error}
        onRetry={() => void items.refetch()}
      />
    );
  }
  const offered = (items.data ?? []).filter((it) => it.catalog === resource.id);
  if (offered.length === 0) {
    return (
      <EmptyState
        icon={Store}
        title={intl.formatMessage(m("marketplace.tab.noItems"))}
        description={intl.formatMessage(m("marketplace.tab.noItemsHelp"))}
      />
    );
  }
  return (
    <ul className="grid gap-3 sm:grid-cols-2">
      {offered.map((it) => (
        <ItemCard key={it.id} item={it} />
      ))}
    </ul>
  );
}

export default withMarketplaceMessages(CatalogItems);
