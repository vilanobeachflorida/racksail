import { Link } from "@tanstack/react-router";
import { History } from "lucide-react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import type { ResourceContext } from "../types";
import { base, list, useHomeOwner, usePoints } from "./api";
import { BackupsMessages } from "./catalog";
import { m } from "./ids";
import { PointList } from "./overview";

/** The restore points of a resource, or of every resource of an account, on its own screen. */
function Tab({ kind, resource }: ResourceContext) {
  const intl = useIntl();
  const owner = useHomeOwner();
  const account = kind === "core.account";
  const points = usePoints({
    owner,
    ...(account ? { account: resource.id } : { resource: resource.id }),
    limit: 20,
  });
  const restore = account
    ? `${base}/restore?account=${encodeURIComponent(resource.id)}`
    : `${base}/restore?resource=${encodeURIComponent(resource.id)}`;
  if (points.isPending) {
    return <Skeleton className="h-40 w-full" />;
  }
  if (points.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("backups.tab.failed"))}
        error={points.error}
        onRetry={() => void points.refetch()}
      />
    );
  }
  const items = list(points.data.points);
  if (items.length === 0) {
    return (
      <EmptyState
        icon={History}
        title={intl.formatMessage(m("backups.tab.empty"))}
        description={intl.formatMessage(m("backups.tab.emptyHelp"))}
        action={
          <Button asChild variant="outline">
            <Link to={base}>{intl.formatMessage(m("backups.card.open"))}</Link>
          </Button>
        }
      />
    );
  }
  return (
    <div className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <p className="text-muted-foreground text-sm">{intl.formatMessage(m("backups.tab.help"))}</p>
        <Button asChild>
          <Link to={restore}>
            <History aria-hidden="true" />
            {intl.formatMessage(m("backups.overview.restore"))}
          </Link>
        </Button>
      </div>
      <PointList points={items} label={intl.formatMessage(m("backups.tab"))} />
    </div>
  );
}

export default function BackupsTab(props: ResourceContext) {
  return (
    <BackupsMessages>
      <Tab {...props} />
    </BackupsMessages>
  );
}
