import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { House } from "lucide-react";
import { useIntl } from "react-intl";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState, StatusDot } from "@/design/components/ui/states";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { useLiveEvents } from "@/lib/live";
import { HomeCatalog } from "./catalog";
import { paths } from "./links";
import { m } from "./m";

type UPSResource = Schemas["HomeUps"];
type PeerResource = Schemas["HomeVpnPeer"];
type NameResource = Schemas["HomeDynamicDns"];

/** The first page of a kind's resources, which the card counts: the home screen loads no more. */
const page = 1000;

/** Where notices of changes to what the card shows stream from. */
const changes = "/api/v1/resources/stream?kind=home.ups&kind=home.vpn_peer&kind=home.dynamic_dns";

/**
 * The home server at a glance: whether the power is on, how many VPN peers
 * are connected and whether the dynamic DNS names are current. It reads
 * the lists itself, so the home screen loads none of the module's screens,
 * and its words load with the screens' own, so they stay out of what the
 * shell loads first.
 */
export default function HomeCard() {
  return (
    <HomeCatalog fallback={<CardSkeleton />}>
      <Summary />
    </HomeCatalog>
  );
}

function CardSkeleton() {
  return (
    <Card aria-busy className="h-full">
      <CardContent className="flex flex-col gap-3 pt-6">
        <Skeleton className="h-5 w-2/3" />
        <Skeleton className="h-5 w-1/2" />
      </CardContent>
    </Card>
  );
}

function Summary() {
  const intl = useIntl();
  const api = useApi();
  const queryClient = useQueryClient();
  const reload = () => void queryClient.invalidateQueries({ queryKey: ["home", "card"] });
  useLiveEvents(changes, ["notice"], reload, reload);
  const ups = useQuery({
    queryKey: ["home", "card", "ups"],
    queryFn: async (): Promise<UPSResource[]> =>
      (await unwrap(api.GET("/api/v1/home/ups", { params: { query: { limit: page } } }))).items ??
      [],
  });
  const peers = useQuery({
    queryKey: ["home", "card", "peers"],
    queryFn: async (): Promise<PeerResource[]> =>
      (await unwrap(api.GET("/api/v1/home/vpn-peers", { params: { query: { limit: page } } })))
        .items ?? [],
  });
  const names = useQuery({
    queryKey: ["home", "card", "names"],
    queryFn: async (): Promise<NameResource[]> =>
      (await unwrap(api.GET("/api/v1/home/dynamic-dns", { params: { query: { limit: page } } })))
        .items ?? [],
  });
  const upsItems = (ups.data ?? []).filter((u) => !u.deletedAt);
  const peerItems = (peers.data ?? []).filter((p) => !p.deletedAt);
  const nameItems = (names.data ?? []).filter((n) => !n.deletedAt);
  const onBattery = upsItems.filter((u) => u.status?.onBattery);
  const connected = peerItems.filter((p) => p.status?.connected).length;
  const stale = nameItems.filter(
    (n) => n.status?.phase === "degraded" || n.status?.phase === "failed",
  ).length;
  const pending = ups.isPending && peers.isPending && names.isPending;
  const failed = [ups, peers, names].find((list) => list.isError);
  const nothing = upsItems.length === 0 && peerItems.length === 0 && nameItems.length === 0;
  return (
    <Card aria-labelledby="home-card" className="h-full">
      <CardHeader>
        <CardTitle id="home-card" className="flex items-center gap-2">
          <House className="size-4" aria-hidden="true" />
          <Link to={paths.overview} className="hover:underline">
            {intl.formatMessage(m("home.home.title"))}
          </Link>
        </CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-2 text-sm">
        {pending ? <Skeleton className="h-12 w-full" /> : null}
        {failed ? (
          <ErrorState
            title={intl.formatMessage(m("home.home.failed"))}
            error={failed.error}
            onRetry={reload}
          />
        ) : null}
        {!pending && !failed && nothing ? (
          <p className="text-muted-foreground">{intl.formatMessage(m("home.home.empty"))}</p>
        ) : null}
        {onBattery.map((u) => (
          <StatusDot
            key={u.id}
            status="error"
            label={intl.formatMessage(m("home.home.onBattery"), {
              ups: u.spec.name,
              charge: u.status?.charge === undefined ? "?" : Math.round(u.status.charge),
            })}
          />
        ))}
        {upsItems.length > 0 && onBattery.length === 0 ? (
          <StatusDot
            status="ok"
            label={intl.formatMessage(m("home.home.power"), { count: upsItems.length })}
          />
        ) : null}
        {peerItems.length > 0 ? (
          <StatusDot
            status={connected > 0 ? "ok" : "off"}
            label={intl.formatMessage(m("home.home.peers"), { connected, peers: peerItems.length })}
          />
        ) : null}
        {stale > 0 ? (
          <StatusDot
            status="warning"
            label={intl.formatMessage(m("home.home.stale"), { count: stale })}
          />
        ) : nameItems.length > 0 ? (
          <StatusDot
            status="ok"
            label={intl.formatMessage(m("home.home.names"), { count: nameItems.length })}
          />
        ) : null}
      </CardContent>
    </Card>
  );
}
