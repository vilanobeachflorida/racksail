import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { Server } from "lucide-react";
import { useIntl } from "react-intl";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState, StatusDot } from "@/design/components/ui/states";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { useLiveEvents } from "@/lib/live";
import type { Move, Server as ServerResource, Standby } from "./api";
import { ClusterMessages } from "./i18n";
import { m } from "./m";

/** The first page of each list, which the card counts: the home screen loads no more. */
const page = 500;

/** Where notices of changes to the cluster's resources stream from. */
const changes =
  "/api/v1/resources/stream?kind=cluster.server&kind=cluster.move&kind=cluster.standby";

/**
 * The cluster at a glance: how many servers answer, which don't, and the
 * moves and standbys that wait for someone. It reads the lists itself, so
 * the home screen loads none of the module's screens for it.
 */
function ClusterCard() {
  const intl = useIntl();
  const t = intl.formatMessage;
  const api = useApi();
  const queryClient = useQueryClient();
  const reload = () => void queryClient.invalidateQueries({ queryKey: ["cluster", "home"] });
  useLiveEvents(changes, ["notice"], reload, reload);
  const servers = useQuery({
    queryKey: ["cluster", "home", "servers"],
    queryFn: async (): Promise<ServerResource[]> =>
      (await unwrap(api.GET("/api/v1/cluster/servers", { params: { query: { limit: page } } })))
        .items ?? [],
  });
  const moves = useQuery({
    queryKey: ["cluster", "home", "moves"],
    queryFn: async (): Promise<Move[]> =>
      (await unwrap(api.GET("/api/v1/cluster/moves", { params: { query: { limit: page } } })))
        .items ?? [],
  });
  const pairs = useQuery({
    queryKey: ["cluster", "home", "standbys"],
    queryFn: async (): Promise<Standby[]> =>
      (
        await unwrap(
          api.GET("/api/v1/cluster/standby-pairs", { params: { query: { limit: page } } }),
        )
      ).items ?? [],
  });
  // Servers still waiting to join answer nobody yet, so they aren't counted.
  const joined = (servers.data ?? []).filter((s) => !s.deletedAt && s.status?.joinedAt);
  const offline = joined.filter((s) => !s.status?.online).length;
  const waiting = (moves.data ?? []).filter(
    (mv) => !mv.deletedAt && (mv.status?.stage === "ready" || mv.status?.stage === "cut-over"),
  ).length;
  const failedMoves = (moves.data ?? []).filter(
    (mv) => !mv.deletedAt && mv.status?.stage === "failed",
  ).length;
  const failedOver = (pairs.data ?? []).filter(
    (p) => !p.deletedAt && p.status?.state === "failed-over",
  ).length;
  // The failure names the list that didn't load, or says some didn't.
  const unread = [
    { what: "servers", query: servers },
    { what: "moves", query: moves },
    { what: "standbys", query: pairs },
  ].filter((r) => r.query.isError);
  const what = unread.length === 1 && unread[0] ? unread[0].what : "some";
  return (
    <Card aria-labelledby="cluster-card" className="h-full">
      <CardHeader>
        <CardTitle id="cluster-card" className="flex items-center gap-2">
          <Server className="size-4" aria-hidden="true" />
          <Link to="/cluster/servers" className="hover:underline">
            {t(m("cluster.home.title"))}
          </Link>
        </CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-2 text-sm">
        {servers.isPending || moves.isPending || pairs.isPending ? (
          <Skeleton className="h-12 w-full" />
        ) : unread.length > 0 ? (
          <ErrorState
            title={t(m("cluster.home.failed"), { what })}
            error={unread[0]?.query.error}
            onRetry={reload}
          />
        ) : joined.length === 0 ? (
          <p className="text-muted-foreground">{t(m("cluster.home.none"))}</p>
        ) : (
          <>
            <p>
              {t(m("cluster.home.summary"), {
                online: joined.length - offline,
                total: joined.length,
              })}
            </p>
            {offline > 0 ? (
              <StatusDot status="error" label={t(m("cluster.home.offline"), { count: offline })} />
            ) : null}
            {failedOver > 0 ? (
              <StatusDot
                status="warning"
                label={t(m("cluster.home.failedOver"), { count: failedOver })}
              />
            ) : null}
            {failedMoves > 0 ? (
              <StatusDot
                status="error"
                label={t(m("cluster.home.movesFailed"), { count: failedMoves })}
              />
            ) : null}
            {waiting > 0 ? (
              <Link to="/cluster/moves" className="hover:underline">
                <StatusDot
                  status="pending"
                  label={t(m("cluster.home.movesWaiting"), { count: waiting })}
                />
              </Link>
            ) : null}
            {offline === 0 && failedOver === 0 && failedMoves === 0 ? (
              <StatusDot status="ok" label={t(m("cluster.home.fine"))} />
            ) : null}
          </>
        )}
      </CardContent>
    </Card>
  );
}

/** The cluster's card on the home screen, once its words have loaded. */
export default function ClusterHomeCard() {
  return (
    <ClusterMessages fallback={<Skeleton className="h-32 w-full" />}>
      <ClusterCard />
    </ClusterMessages>
  );
}
