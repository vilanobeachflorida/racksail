import { FolderTree } from "lucide-react";
import { useMemo } from "react";
import { useIntl } from "react-intl";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import type { ResourceContext } from "@/modules/types";
import { useShares } from "../api";
import { m, withScreenMessages } from "../parts";
import { ShareRow } from "../screens/shares";

/** A storage pool's Shares tab: the shares whose volumes are in it. */
function PoolShares({ resource }: ResourceContext) {
  const intl = useIntl();
  const { shares, isPending, isError, error, refetch } = useShares();
  const here = useMemo(
    () =>
      shares
        .filter((s) => s.status?.pool === resource.id)
        .sort((a, b) => a.spec.name.localeCompare(b.spec.name)),
    [shares, resource.id],
  );
  if (isPending) {
    return <Skeleton className="h-32 w-full" />;
  }
  if (isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("shares.poolTab.failed"))}
        error={error}
        onRetry={() => void refetch()}
      />
    );
  }
  if (here.length === 0) {
    return (
      <EmptyState
        icon={FolderTree}
        title={intl.formatMessage(m("shares.poolTab.empty"))}
        description={intl.formatMessage(m("shares.poolTab.emptyHelp"))}
      />
    );
  }
  return (
    <ul className="flex flex-col gap-2" aria-label={intl.formatMessage(m("shares.poolTab.list"))}>
      {here.map((s) => (
        <ShareRow key={s.id} share={s} />
      ))}
    </ul>
  );
}

export default withScreenMessages(PoolShares);
