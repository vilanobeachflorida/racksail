import { Link } from "@tanstack/react-router";
import { lazy, Suspense } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import {
  Card,
  CardContent,
  CardDescription,
  CardFooter,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState, StatusDot } from "@/design/components/ui/states";
import { useBanCount, useInventory, useNetworkUpdates, usePendingChange } from "./hooks";
import { m } from "./text";

// The banner and its words load only while a change waits to be kept.
const Banner = lazy(async () => ({ default: (await import("./countdown")).CountdownBanner }));

/** How many bans are in force, for people who may see them. */
function Bans() {
  const intl = useIntl();
  const bans = useBanCount();
  return (
    <>
      <dt className="text-muted-foreground">{intl.formatMessage(m("network.card.bans"))}</dt>
      <dd className="tabular-nums">
        {bans.data !== undefined ? intl.formatNumber(bans.data) : <Skeleton className="h-4 w-8" />}
      </dd>
    </>
  );
}

/** The home screen's network card: the server's name, its links and addresses, and a change waiting to be kept. */
export default function NetworkCard() {
  const intl = useIntl();
  const allowed = usePermission();
  useNetworkUpdates();
  const inventory = useInventory();
  const pending = usePendingChange();
  const interfaces = (inventory.data?.interfaces ?? []).filter(
    (i) => i.type !== "loopback" && i.name !== "lo",
  );
  const up = interfaces.filter((i) => i.up && i.carrier).length;
  const addresses = interfaces.reduce(
    (n, i) => n + (i.addresses ?? []).filter((a) => a.scope !== "link").length,
    0,
  );
  return (
    <Card aria-labelledby="network-card-title" className="h-full">
      <CardHeader>
        <CardTitle id="network-card-title">{intl.formatMessage(m("network.name"))}</CardTitle>
        {inventory.data ? (
          <CardDescription translate="no">
            {inventory.data.fqdn || inventory.data.hostname}
          </CardDescription>
        ) : null}
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {pending.data ? (
          <Suspense fallback={null}>
            <Banner />
          </Suspense>
        ) : null}
        {inventory.isPending ? (
          <Skeleton className="h-12 w-full" />
        ) : inventory.isError ? (
          <ErrorState
            title={intl.formatMessage(m("network.load_failed"))}
            error={inventory.error}
            onRetry={() => void inventory.refetch()}
          />
        ) : (
          <dl className="grid grid-cols-[1fr_auto] gap-x-4 gap-y-1 text-sm">
            <dt className="text-muted-foreground">{intl.formatMessage(m("network.card.links"))}</dt>
            <dd>
              <StatusDot
                status={up === interfaces.length ? "ok" : "warning"}
                label={intl.formatMessage(m("network.card.links_up"), {
                  up,
                  total: interfaces.length,
                })}
              />
            </dd>
            <dt className="text-muted-foreground">
              {intl.formatMessage(m("network.card.addresses"))}
            </dt>
            <dd className="tabular-nums">{intl.formatNumber(addresses)}</dd>
            {allowed("network.firewall.read") ? <Bans /> : null}
          </dl>
        )}
      </CardContent>
      <CardFooter>
        <Link
          to="/network"
          className="text-primary text-sm underline-offset-4 hover:underline focus-visible:focus-ring"
        >
          {intl.formatMessage(m("network.card.open"))}
        </Link>
      </CardFooter>
    </Card>
  );
}
