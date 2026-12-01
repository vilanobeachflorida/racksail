import { Link } from "@tanstack/react-router";
import { ArrowUpCircle, Plus, Server as ServerIcon } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { useResourceChanges } from "@/app/screens/resources/actions";
import { PhaseBadge, When } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Alert, Badge } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useFormat } from "@/lib/format";
import { asResource, sameRelease, share, useHub, useServers } from "../api";
import { m } from "../m";
import { ClusterScreen, OnlineBadge, problemText, SkewBadge } from "../parts";

/** The hub the servers join and connect to, and the panel's release. */
function HubCard() {
  const intl = useIntl();
  const hub = useHub();
  if (hub.isPending) {
    return <Skeleton className="h-24" />;
  }
  if (hub.isError || !hub.data) {
    return (
      <ErrorState
        title={intl.formatMessage(m("cluster.hub.failed"))}
        error={hub.error}
        onRetry={() => void hub.refetch()}
      />
    );
  }
  const h = hub.data;
  return (
    <Card>
      <CardHeader>
        <CardTitle>{intl.formatMessage(m("cluster.hub.title"))}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-2 text-sm">
        {h.problem ? (
          <Alert tone="danger" title={intl.formatMessage(m("cluster.hub.down"))}>
            {problemText(intl, h.problem)}
          </Alert>
        ) : null}
        <dl className="grid grid-cols-[max-content_1fr] gap-x-4 gap-y-1">
          <dt className="text-muted-foreground">{intl.formatMessage(m("cluster.hub.state"))}</dt>
          <dd>
            {h.running ? (
              <Badge variant="success">{intl.formatMessage(m("cluster.hub.listening"))}</Badge>
            ) : (
              <Badge variant="neutral">{intl.formatMessage(m("cluster.hub.idle"))}</Badge>
            )}
          </dd>
          {h.join ? (
            <>
              <dt className="text-muted-foreground">{intl.formatMessage(m("cluster.hub.join"))}</dt>
              <dd className="font-mono text-xs">{h.join}</dd>
            </>
          ) : null}
          {h.fingerprint ? (
            <>
              <dt className="text-muted-foreground">
                {intl.formatMessage(m("cluster.hub.fingerprint"))}
              </dt>
              <dd className="break-all font-mono text-xs">{h.fingerprint}</dd>
            </>
          ) : null}
          <dt className="text-muted-foreground">{intl.formatMessage(m("cluster.hub.version"))}</dt>
          <dd className="font-mono text-xs">{h.version}</dd>
        </dl>
      </CardContent>
    </Card>
  );
}

/** The cluster's servers with whether each answers, its release and its room. */
function Servers() {
  const intl = useIntl();
  const t = intl.formatMessage;
  const format = useFormat();
  const allowed = usePermission();
  const { kind, servers, isPending, isError, error, refetch } = useServers();
  const hub = useHub();
  const changes = useResourceChanges();
  const live = servers.filter((s) => !s.deletedAt);
  // A rolling upgrade is one change set upgrading the servers in turn: the
  // panel waits for each to come back on its release before the next, and
  // stops at the first that doesn't.
  const outdated = live.filter(
    (s) => s.status?.joinedAt && !sameRelease(s.status.version, hub.data?.version),
  );
  const upgrade = kind?.actions?.find((a) => a.name === "upgrade");
  return (
    <div className="flex flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex flex-col gap-1">
          <h1 className="font-semibold text-2xl">{t(m("cluster.servers.title"))}</h1>
          <p className="text-muted-foreground text-sm">{t(m("cluster.servers.description"))}</p>
        </div>
        <div className="flex flex-wrap gap-2">
          {kind && upgrade && outdated.length > 0 && allowed("cluster.server.upgrade") ? (
            <Button
              aria-haspopup="dialog"
              variant="outline"
              onClick={() =>
                changes.launch({ kind, resources: outdated.map(asResource), action: upgrade })
              }
            >
              <ArrowUpCircle aria-hidden="true" />
              {t(m("cluster.servers.upgradeAll"), { count: outdated.length })}
            </Button>
          ) : null}
          {allowed("cluster.server.join") ? (
            <Button asChild>
              <Link to="/cluster/servers/new">
                <Plus aria-hidden="true" />
                {t(m("cluster.servers.add"))}
              </Link>
            </Button>
          ) : null}
        </div>
      </header>
      {changes.dialog}
      <HubCard />
      {isPending ? (
        <Skeleton className="h-40" />
      ) : isError ? (
        <ErrorState
          title={t(m("cluster.servers.failed"))}
          error={error}
          onRetry={() => void refetch()}
        />
      ) : live.length === 0 ? (
        <EmptyState
          icon={ServerIcon}
          title={t(m("cluster.servers.empty"))}
          description={t(m("cluster.servers.emptyHelp"))}
        />
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{t(m("cluster.servers.name"))}</TableHead>
              <TableHead>{t(m("cluster.servers.roles"))}</TableHead>
              <TableHead>{t(m("cluster.servers.health"))}</TableHead>
              <TableHead>{t(m("cluster.servers.release"))}</TableHead>
              <TableHead>{t(m("cluster.servers.accounts"))}</TableHead>
              <TableHead>{t(m("cluster.servers.memory"))}</TableHead>
              <TableHead>{t(m("cluster.servers.disk"))}</TableHead>
              <TableHead>{t(m("cluster.servers.seen"))}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {live.map((s) => {
              const mem = share(s.status?.memoryAvailableBytes, s.status?.memoryBytes);
              const disk = share(s.status?.diskFreeBytes, s.status?.diskBytes);
              return (
                <TableRow key={s.id}>
                  <TableCell>
                    <div className="flex flex-col gap-1">
                      <Link
                        className="font-medium underline-offset-4 hover:underline"
                        to={`/cluster/servers/${encodeURIComponent(s.id)}`}
                      >
                        {s.spec.name}
                      </Link>
                      {s.spec.drain ? (
                        <span className="text-muted-foreground text-xs">
                          {t(m("cluster.server.drained"))}
                        </span>
                      ) : null}
                    </div>
                  </TableCell>
                  <TableCell className="text-xs">
                    {intl.formatList(
                      (s.spec.roles ?? []).map((r) => t(m(`cluster.role.${r}`))),
                      { type: "unit" },
                    )}
                  </TableCell>
                  <TableCell>
                    <div className="flex flex-wrap gap-1">
                      <OnlineBadge status={s.status} />
                      <PhaseBadge phase={s.status?.phase ?? "pending"} />
                    </div>
                  </TableCell>
                  <TableCell>
                    <div className="flex flex-col gap-1">
                      <span className="font-mono text-xs">{s.status?.version ?? ""}</span>
                      <SkewBadge skew={s.status?.skew} />
                    </div>
                  </TableCell>
                  <TableCell className="tabular-nums">{s.status?.accounts ?? 0}</TableCell>
                  <TableCell className="tabular-nums">
                    {mem === undefined
                      ? "-"
                      : t(m("cluster.capacity.freeShare"), { share: format.percent(mem, 0) })}
                  </TableCell>
                  <TableCell className="tabular-nums">
                    {disk === undefined
                      ? "-"
                      : t(m("cluster.capacity.freeShare"), { share: format.percent(disk, 0) })}
                  </TableCell>
                  <TableCell>
                    <When time={s.status?.lastSeen} />
                  </TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
      )}
    </div>
  );
}

/** /cluster/servers: the cluster's servers, their health and their capacity. */
export default function ServersScreen() {
  return <ClusterScreen>{() => <Servers />}</ClusterScreen>;
}
