import { Link } from "@tanstack/react-router";
import { useIntl } from "react-intl";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState, StatusDot } from "@/design/components/ui/states";
import { useFormat } from "@/lib/format";
import { StorageMessages } from "./catalog";
import { healthStatus, useDisks, usedShare, usePools } from "./data";
import { m } from "./ids";
import { base, HealthDot, UsageBar } from "./parts";

function Loading() {
  return (
    <div className="flex flex-col gap-2" aria-busy="true">
      <Skeleton className="h-4 w-2/3" />
      <Skeleton className="h-4 w-1/2" />
    </div>
  );
}

/**
 * The home screen's card: each pool's health and space, and disks that need
 * attention. The home screen shows a module's card as it is, so the card
 * has the frame and title of the screen's own.
 */
export default function StorageCard() {
  const intl = useIntl();
  return (
    <Card aria-labelledby="storage-card-title">
      <CardHeader>
        <CardTitle id="storage-card-title">
          <Link to={base} className="hover:underline focus-visible:focus-ring">
            {intl.formatMessage(m("storage.name"))}
          </Link>
        </CardTitle>
      </CardHeader>
      <CardContent>
        <StorageMessages optional fallback={<Loading />}>
          <Summary />
        </StorageMessages>
      </CardContent>
    </Card>
  );
}

function Summary() {
  const intl = useIntl();
  const f = useFormat();
  const pools = usePools();
  const disks = useDisks();
  if (pools.error || disks.error) {
    return (
      <ErrorState
        title={intl.formatMessage(m("storage.card.failed"))}
        error={pools.error ?? disks.error}
        onRetry={() => {
          void pools.refetch();
          void disks.refetch();
        }}
      />
    );
  }
  if (pools.pending || disks.pending) {
    return <Loading />;
  }
  const troubled = disks.items.filter(
    (d) => d.status?.health === "failing" || d.status?.health === "warning",
  );
  if (pools.items.length === 0) {
    return (
      <p className="text-muted-foreground text-sm">
        {intl.formatMessage(m("storage.card.empty"))}{" "}
        <Link
          to={`${base}/pools/new`}
          className="text-primary hover:underline focus-visible:focus-ring"
        >
          {intl.formatMessage(m("storage.pools.new"))}
        </Link>
      </p>
    );
  }
  return (
    <div className="flex flex-col gap-3">
      <ul className="flex flex-col gap-3">
        {pools.items.map((p) => {
          const share = usedShare(p.status);
          return (
            <li key={p.id} className="flex flex-col gap-1">
              <div className="flex items-center justify-between gap-2">
                <Link
                  to={`${base}/pools/${p.id}`}
                  className="font-medium hover:underline focus-visible:focus-ring"
                >
                  {p.spec.name}
                </Link>
                <HealthDot health={p.status?.health} />
              </div>
              {share !== undefined && p.status?.sizeBytes ? (
                <UsageBar used={p.status.usedBytes ?? 0} size={p.status.sizeBytes} />
              ) : null}
            </li>
          );
        })}
      </ul>
      {troubled.length > 0 ? (
        <ul className="flex flex-col gap-1 border-border border-t pt-2">
          {troubled.map((d) => (
            <li key={d.id}>
              <Link
                to={`${base}/disks/${d.id}`}
                className="hover:underline focus-visible:focus-ring"
              >
                <StatusDot
                  status={healthStatus(d.status?.health)}
                  label={intl.formatMessage(
                    d.status?.health === "failing"
                      ? m("storage.card.diskFailing")
                      : m("storage.card.diskWarning"),
                    { disk: d.spec.label || d.spec.serial },
                  )}
                />
              </Link>
            </li>
          ))}
        </ul>
      ) : (
        <p className="text-muted-foreground text-xs">
          {intl.formatMessage(m("storage.card.disks"), {
            count: disks.items.length,
            size: f.bytes(pools.items.reduce((sum, p) => sum + (p.status?.sizeBytes ?? 0), 0)),
          })}
        </p>
      )}
    </div>
  );
}
