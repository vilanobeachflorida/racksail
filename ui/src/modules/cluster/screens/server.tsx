import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { ArrowLeft, ArrowUpCircle, KeyRound, Pencil, RefreshCw, Trash2 } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { useResourceChanges } from "@/app/screens/resources/actions";
import { PhaseBadge, When } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Alert, Badge } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import { codedText } from "@/lib/coded";
import { asResource, type JoinTicket, newToken, useServer } from "../api";
import { m } from "../m";
import {
  ClusterScreen,
  Meter,
  OnlineBadge,
  PanelOnlyNote,
  SkewBadge,
  TicketView,
  useChange,
  usePanelOnly,
} from "../parts";

/** A server of the cluster: whether it answers, its release, its room and what can be done with it. */
function ServerDetail() {
  const intl = useIntl();
  const t = intl.formatMessage;
  const navigate = useNavigate();
  const allowed = usePermission();
  const { id } = useParams({ strict: false }) as { id: string };
  const { kind, server, isPending, isError, error, refetch } = useServer(id);
  const changes = useResourceChanges();
  const api = useApi();
  const change = useChange();
  const [ticket, setTicket] = useState<JoinTicket | null>(null);
  const panelOnly = usePanelOnly();

  if (isPending || !kind) {
    return (
      <div className="mx-auto flex max-w-5xl flex-col gap-4">
        <Skeleton className="h-10 w-64" />
        <Skeleton className="h-48 w-full" />
      </div>
    );
  }
  if (isError || !server) {
    return (
      <ErrorState
        className="mx-auto max-w-5xl"
        title={t(m("cluster.server.failed"))}
        error={error}
        headingLevel={1}
        onRetry={() => void refetch()}
      />
    );
  }
  const st = server.status;
  const launch = (name: string) => {
    const a = kind.actions?.find((x) => x.name === name);
    if (a) {
      changes.launch({ kind, resources: [asResource(server)], action: a });
    }
  };
  const joined = Boolean(st?.joinedAt);
  // Accounts go on a server with the web role, and database servers on
  // one with the database role, which then goes without Adminer alone.
  const web = (server.spec.roles ?? []).includes("web");
  const apart = web
    ? panelOnly
    : (server.spec.roles ?? []).includes("database")
      ? panelOnly.filter((item) => item === "adminer")
      : [];
  return (
    <div className="mx-auto flex max-w-5xl flex-col gap-6">
      <div>
        <Button asChild variant="ghost" size="sm">
          <Link activeOptions={{ exact: true }} to="/cluster/servers">
            <ArrowLeft aria-hidden="true" />
            {t(m("cluster.servers.title"))}
          </Link>
        </Button>
      </div>
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex flex-col gap-2">
          <h1 className="font-semibold text-2xl">{server.spec.name}</h1>
          <div className="flex flex-wrap items-center gap-2">
            <OnlineBadge status={st} />
            <PhaseBadge phase={st?.phase ?? "pending"} />
            {server.spec.drain ? (
              <Badge variant="warning">{t(m("cluster.server.drained"))}</Badge>
            ) : null}
            {(server.spec.roles ?? []).map((r) => (
              <Badge key={r} variant="outline">
                {t(m(`cluster.role.${r}`))}
              </Badge>
            ))}
          </div>
        </div>
        <div className="flex flex-wrap gap-2">
          {allowed("cluster.server.refresh") ? (
            <Button aria-haspopup="dialog" variant="outline" onClick={() => launch("refresh")}>
              <RefreshCw aria-hidden="true" />
              {t(m("cluster.server.refresh"))}
            </Button>
          ) : null}
          {joined && allowed("cluster.server.upgrade") ? (
            <Button aria-haspopup="dialog" variant="outline" onClick={() => launch("upgrade")}>
              <ArrowUpCircle aria-hidden="true" />
              {t(m("cluster.server.upgrade"))}
            </Button>
          ) : null}
          {!joined && allowed("cluster.server.join") ? (
            <Button
              aria-haspopup="dialog"
              variant="outline"
              onClick={() =>
                change.start(
                  t(m("cluster.server.tokenTitle"), { name: server.spec.name }),
                  t(m("cluster.server.tokenHelp")),
                  {
                    send: async (options) => {
                      const out = await newToken(api, id, 24, options.dryRun === true);
                      if (!options.dryRun) {
                        setTicket(out);
                      }
                      return out.changeSet as unknown as ChangeSet;
                    },
                    // A new token is made for each request, so applying
                    // sends it again rather than the preview.
                    carriesSecrets: true,
                  },
                )
              }
            >
              <KeyRound aria-hidden="true" />
              {t(m("cluster.server.newToken"))}
            </Button>
          ) : null}
          {allowed("cluster.server.update") ? (
            <Button asChild variant="outline">
              <Link to={`/cluster/servers/${encodeURIComponent(server.id)}/edit`}>
                <Pencil aria-hidden="true" />
                {t(m("cluster.server.edit"))}
              </Link>
            </Button>
          ) : null}
          {allowed("cluster.server.delete") ? (
            <Button
              aria-haspopup="dialog"
              variant="outline"
              onClick={() =>
                changes.launch({
                  kind,
                  resources: [asResource(server)],
                  onApplied: () => void navigate({ to: "/cluster/servers" }),
                })
              }
            >
              <Trash2 aria-hidden="true" />
              {t(m("cluster.server.remove"))}
            </Button>
          ) : null}
        </div>
      </header>
      {st?.message ? (
        <Alert tone={st.phase === "ready" ? "info" : "warning"}>{codedText(intl, st)}</Alert>
      ) : null}
      {ticket ? <TicketView ticket={ticket} /> : null}
      <PanelOnlyNote
        title={t(m("cluster.panelOnly.server"), {
          name: server.spec.name,
          web: web ? "yes" : "no",
        })}
        items={apart}
      />
      <div className="grid gap-4 md:grid-cols-2">
        <Card>
          <CardHeader>
            <CardTitle>{t(m("cluster.server.about"))}</CardTitle>
          </CardHeader>
          <CardContent>
            <dl className="grid grid-cols-[max-content_1fr] gap-x-4 gap-y-2 text-sm">
              <dt className="text-muted-foreground">{t(m("cluster.server.address"))}</dt>
              <dd className="font-mono text-xs">{server.spec.address ?? "-"}</dd>
              {server.spec.publicAddresses?.length ? (
                <>
                  <dt className="text-muted-foreground">
                    {t(m("cluster.server.publicAddresses"))}
                  </dt>
                  <dd className="font-mono text-xs">{server.spec.publicAddresses.join(", ")}</dd>
                </>
              ) : null}
              <dt className="text-muted-foreground">{t(m("cluster.server.hostname"))}</dt>
              <dd className="font-mono text-xs">{st?.hostname ?? "-"}</dd>
              <dt className="text-muted-foreground">{t(m("cluster.server.joined"))}</dt>
              <dd>{st?.joinedAt ? <When time={st.joinedAt} /> : "-"}</dd>
              {!joined && st?.tokenExpires ? (
                <>
                  <dt className="text-muted-foreground">{t(m("cluster.server.tokenExpires"))}</dt>
                  <dd>
                    <When time={st.tokenExpires} />
                  </dd>
                </>
              ) : null}
              <dt className="text-muted-foreground">{t(m("cluster.server.lastSeen"))}</dt>
              <dd>{st?.lastSeen ? <When time={st.lastSeen} /> : "-"}</dd>
              <dt className="text-muted-foreground">{t(m("cluster.server.release"))}</dt>
              <dd className="flex items-center gap-2">
                <span className="font-mono text-xs">{st?.version ?? "-"}</span>
                <SkewBadge skew={st?.skew} />
              </dd>
              <dt className="text-muted-foreground">{t(m("cluster.server.hardware"))}</dt>
              <dd className="text-xs">
                {st?.cpu
                  ? t(m("cluster.server.hardwareValue"), {
                      cpu: st.cpu,
                      cpus: st.cpus ?? 0,
                      arch: st.arch ?? "",
                    })
                  : "-"}
              </dd>
              <dt className="text-muted-foreground">{t(m("cluster.server.labels"))}</dt>
              <dd className="font-mono text-xs">
                {Object.entries(server.spec.labels ?? {})
                  .map(([k, v]) => `${k}=${v}`)
                  .join(", ") || "-"}
              </dd>
            </dl>
          </CardContent>
        </Card>
        <Card>
          <CardHeader>
            <CardTitle>{t(m("cluster.server.capacity"))}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            <Meter
              label={t(m("cluster.servers.memory"))}
              free={st?.memoryAvailableBytes}
              total={st?.memoryBytes}
              binary
            />
            <Meter
              label={t(m("cluster.servers.disk"))}
              free={st?.diskFreeBytes}
              total={st?.diskBytes}
            />
            <dl className="grid grid-cols-[max-content_1fr] gap-x-4 gap-y-2 text-sm">
              <dt className="text-muted-foreground">{t(m("cluster.servers.accounts"))}</dt>
              <dd className="tabular-nums">
                {server.spec.maxAccounts
                  ? t(m("cluster.server.accountsOf"), {
                      count: st?.accounts ?? 0,
                      limit: server.spec.maxAccounts,
                    })
                  : (st?.accounts ?? 0)}
              </dd>
              <dt className="text-muted-foreground">{t(m("cluster.server.load"))}</dt>
              <dd className="tabular-nums">{st?.load ?? "-"}</dd>
              <dt className="text-muted-foreground">{t(m("cluster.server.checked"))}</dt>
              <dd>{st?.checkedAt ? <When time={st.checkedAt} /> : "-"}</dd>
            </dl>
          </CardContent>
        </Card>
      </div>
      {changes.dialog}
      {change.dialog}
    </div>
  );
}

/** /cluster/servers/$id: one server of the cluster. */
export default function ServerScreen() {
  return <ClusterScreen>{() => <ServerDetail />}</ClusterScreen>;
}
