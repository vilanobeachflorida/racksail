import { ArchiveRestore, ArrowRight, Copy, Plus, X } from "lucide-react";
import { Fragment, useState } from "react";
import { useIntl } from "react-intl";
import { copyText } from "@/app/identity/util";
import { isOn, useModuleStates, usePermission } from "@/app/modules";
import { useResourceChanges } from "@/app/screens/resources/actions";
import { createResource } from "@/app/screens/resources/api";
import { PhaseBadge, When } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Alert, Badge } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import {
  asResource,
  type DatabaseReplica,
  type Server,
  type Standby,
  serverName,
  usePanelStandby,
  useServers,
  useStandbys,
} from "../api";
import { m } from "../m";
import { ClusterScreen, StateBadge, useChange } from "../parts";
import { StandbyForm } from "../standby-form";

/** The command that makes the standby panel's server the panel. */
const promoteCommand = "sudo racksail agent promote --yes";

/** The actions a pair offers in its state. */
function pairActions(pair: Standby): ("copy" | "failover" | "failback")[] {
  switch (pair.status?.state) {
    case "failed-over":
      return ["failback"];
    // One that failed, or that the panel stopped in the middle of, can be
    // tried again.
    case "failing-over":
      return pair.status?.error ? ["failover"] : [];
    case "failing-back":
      return pair.status?.error ? ["failback"] : [];
    default:
      return pair.status?.lastCopy ? ["copy", "failover"] : ["copy"];
  }
}

/** How each state of a replica shows. */
const replicaVariants = {
  following: "success",
  connecting: "warning",
  broken: "danger",
  missing: "neutral",
  promoted: "info",
} as const;

/**
 * How the replicas of a pair's database servers stand: on the standby, or
 * on the primary while the pair fails back.
 */
function PairReplicas({
  replicas,
  servers,
}: {
  replicas: readonly DatabaseReplica[];
  servers: readonly Server[];
}) {
  const intl = useIntl();
  const t = intl.formatMessage;
  const format = useFormat();
  const [first] = replicas;
  if (!first) {
    return null;
  }
  const on = serverName(servers, first.on, "");
  return (
    <div className="flex flex-col gap-2 text-sm">
      <h3 className="font-medium">
        {t(m("cluster.standby.replicas"), { server: on, panel: first.on ? "no" : "yes" })}
      </h3>
      <dl className="grid grid-cols-[max-content_1fr] gap-x-4 gap-y-2">
        {replicas.map((r) => (
          <Fragment key={r.server}>
            <dt className="text-muted-foreground">{r.name || r.server}</dt>
            <dd className="flex flex-col gap-1">
              <span className="flex flex-wrap items-center gap-2">
                <Badge variant={replicaVariants[r.state]}>
                  {t(m(`cluster.replica.${r.state}`))}
                </Badge>
                {r.state === "following" ? (
                  <span className="text-muted-foreground text-xs">
                    {r.lagSeconds
                      ? t(m("cluster.standby.replicaBehind"), {
                          lag: format.duration(r.lagSeconds),
                        })
                      : t(m("cluster.standby.replicaCurrent"))}
                  </span>
                ) : null}
              </span>
              {r.error ? <span className="text-muted-foreground text-xs">{r.error}</span> : null}
            </dd>
          </Fragment>
        ))}
      </dl>
    </div>
  );
}

/** One standby pair: its servers, its copies and what can be done with it. */
function PairCard({ pair, servers }: { pair: Standby; servers: readonly Server[] }) {
  const intl = useIntl();
  const t = intl.formatMessage;
  const format = useFormat();
  const allowed = usePermission();
  const states = useModuleStates();
  const { kind } = useStandbys();
  const changes = useResourceChanges();
  const st = pair.status;
  const panel = t(m("cluster.moves.panel"));
  // The panel's own server answers whenever this shows.
  const primaryAnswers =
    !pair.spec.primary || servers.some((s) => s.id === pair.spec.primary && s.status?.online);
  const run = (action: string) => {
    const a = kind?.actions?.find((x) => x.name === action);
    if (kind && a) {
      changes.launch({ kind, resources: [asResource(pair)], action: a });
    }
  };
  return (
    <Card>
      <CardHeader className="flex flex-row flex-wrap items-start justify-between gap-3">
        <div className="flex flex-col gap-2">
          <CardTitle>{pair.spec.name}</CardTitle>
          <span className="inline-flex items-center gap-2 text-muted-foreground text-sm">
            <span>{serverName(servers, pair.spec.primary, panel)}</span>
            <ArrowRight aria-hidden="true" className="size-3" />
            <span>{serverName(servers, pair.spec.standby, panel)}</span>
          </span>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <StateBadge state={st?.state} />
          <PhaseBadge phase={st?.phase ?? "pending"} />
        </div>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        {st?.state === "failed-over" ? (
          <Alert tone="warning" title={t(m("cluster.standby.servingTitle"))}>
            {!primaryAnswers
              ? t(m("cluster.standby.serving"))
              : st.unfrozen
                ? t(m("cluster.standby.servingUnfrozen"), { reason: st.unfrozen })
                : t(m("cluster.standby.servingPrimaryUp"))}
          </Alert>
        ) : null}
        {st?.state === "standing-by" && st.down && st.reached ? (
          <Alert tone="warning">{t(m("cluster.standby.reached"))}</Alert>
        ) : null}
        {st?.error ? <Alert tone="danger">{st.error}</Alert> : null}
        {pair.spec.failover?.method !== "floating-ip" && !isOn(states, "dns") ? (
          <Alert tone="warning">{t(m("cluster.standby.noDns"))}</Alert>
        ) : null}
        <dl className="grid grid-cols-[max-content_1fr] gap-x-4 gap-y-2 text-sm">
          <dt className="text-muted-foreground">{t(m("cluster.standby.lastCopy"))}</dt>
          <dd>
            {st?.lastCopy ? <When time={st.lastCopy} /> : t(m("cluster.standby.noCopy"))}
            {st?.bytes ? (
              <span className="block text-muted-foreground text-xs">
                {t(m("cluster.standby.sent"), { size: format.bytes(st.bytes) })}
              </span>
            ) : null}
          </dd>
          {st?.nextCopy && !pair.spec.paused ? (
            <>
              <dt className="text-muted-foreground">{t(m("cluster.standby.nextCopy"))}</dt>
              <dd>
                <When time={st.nextCopy} />
              </dd>
            </>
          ) : null}
          {pair.spec.paused ? (
            <>
              <dt className="text-muted-foreground">{t(m("cluster.standby.copies"))}</dt>
              <dd>{t(m("cluster.standby.paused"))}</dd>
            </>
          ) : null}
          <dt className="text-muted-foreground">{t(m("cluster.standby.method"))}</dt>
          <dd>
            {pair.spec.failover?.method === "floating-ip"
              ? t(m("cluster.standby.methodFloating"))
              : t(m("cluster.standby.methodDns"))}
            {pair.spec.failover?.automatic ? (
              <span className="block text-muted-foreground text-xs">
                {t(m("cluster.standby.automaticAfter"), {
                  minutes: pair.spec.failover.afterMinutes ?? 5,
                })}
              </span>
            ) : null}
          </dd>
          {st?.failedOver ? (
            <>
              <dt className="text-muted-foreground">{t(m("cluster.standby.failedOver"))}</dt>
              <dd>
                <When time={st.failedOver} />
              </dd>
            </>
          ) : null}
          {st?.down ? (
            <>
              <dt className="text-muted-foreground">{t(m("cluster.standby.down"))}</dt>
              <dd>
                <When time={st.down} />
              </dd>
            </>
          ) : null}
        </dl>
        <PairReplicas replicas={st?.replicas ?? []} servers={servers} />
        <div className="flex flex-wrap gap-2">
          {pairActions(pair)
            .filter((a) => allowed(`cluster.standby.${a}`))
            .map((a) => (
              <Button key={a} variant="outline" size="sm" onClick={() => run(a)}>
                {t(m(`cluster.standby.action.${a}`))}
              </Button>
            ))}
          {kind && allowed("cluster.standby.delete") ? (
            <Button
              aria-haspopup="dialog"
              variant="ghost"
              size="sm"
              onClick={() => changes.launch({ kind, resources: [asResource(pair)] })}
            >
              {t(m("cluster.standby.remove"))}
            </Button>
          ) : null}
        </div>
      </CardContent>
      {changes.dialog}
    </Card>
  );
}

/** The standby panel: where Litestream's replica goes and how to promote it. */
function PanelStandbyCard({ servers }: { servers: readonly Server[] }) {
  const intl = useIntl();
  const t = intl.formatMessage;
  const api = useApi();
  const allowed = usePermission();
  const { kind, standby, isPending } = usePanelStandby();
  const changes = useResourceChanges();
  const change = useChange();
  const [server, setServer] = useState("");
  const [copied, setCopied] = useState(false);
  const joined = servers.filter((s) => !s.deletedAt && s.status?.joinedAt);
  const ship = kind?.actions?.find((a) => a.name === "ship");
  const setUp = () => {
    if (!kind || server === "") {
      return;
    }
    change.start(
      t(m("cluster.panelStandby.changeTitle")),
      t(m("cluster.panelStandby.changeHelp")),
      {
        send: (options) => createResource(api, kind, { spec: { server } }, options),
      },
    );
  };
  return (
    <Card>
      <CardHeader>
        <CardTitle>{t(m("cluster.panelStandby.title"))}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-4 text-sm">
        <p className="text-muted-foreground">{t(m("cluster.panelStandby.description"))}</p>
        {isPending ? (
          <Skeleton className="h-16" />
        ) : standby && !standby.deletedAt ? (
          <>
            <dl className="grid grid-cols-[max-content_1fr] gap-x-4 gap-y-2">
              <dt className="text-muted-foreground">{t(m("cluster.panelStandby.server"))}</dt>
              <dd className="flex items-center gap-2">
                {serverName(servers, standby.spec.server, t(m("cluster.moves.panel")))}
                <PhaseBadge phase={standby.status?.phase ?? "pending"} />
              </dd>
              <dt className="text-muted-foreground">{t(m("cluster.panelStandby.shipped"))}</dt>
              <dd>
                {standby.status?.shipped ? (
                  <When time={standby.status.shipped} />
                ) : (
                  t(m("cluster.panelStandby.notYet"))
                )}
              </dd>
              <dt className="text-muted-foreground">{t(m("cluster.panelStandby.key"))}</dt>
              <dd>
                {standby.status?.keyCopied
                  ? t(m("cluster.panelStandby.keyCopied"))
                  : t(m("cluster.panelStandby.notYet"))}
              </dd>
            </dl>
            {standby.status?.error ? <Alert tone="danger">{standby.status.error}</Alert> : null}
            <div className="flex flex-col gap-2">
              <p>{t(m("cluster.panelStandby.promote"))}</p>
              <pre
                translate="no"
                className="overflow-x-auto rounded-md bg-muted p-3 font-mono text-xs"
              >
                {promoteCommand}
              </pre>
              <div className="flex flex-wrap gap-2">
                <Button
                  variant="outline"
                  size="sm"
                  onClick={() => void copyText(promoteCommand).then(setCopied)}
                >
                  <Copy aria-hidden="true" />
                  {t(copied ? m("cluster.ticket.copied") : m("cluster.panelStandby.copy"))}
                </Button>
                {kind &&
                ship &&
                standby.status?.promotedServer !== standby.spec.server &&
                allowed("cluster.panel_standby.ship") ? (
                  <Button
                    aria-haspopup="dialog"
                    variant="outline"
                    size="sm"
                    onClick={() =>
                      changes.launch({ kind, resources: [asResource(standby)], action: ship })
                    }
                  >
                    {t(m("cluster.panelStandby.ship"))}
                  </Button>
                ) : null}
                {kind && allowed("cluster.panel_standby.delete") ? (
                  <Button
                    aria-haspopup="dialog"
                    variant="ghost"
                    size="sm"
                    onClick={() => changes.launch({ kind, resources: [asResource(standby)] })}
                  >
                    {t(m("cluster.panelStandby.remove"))}
                  </Button>
                ) : null}
              </div>
            </div>
          </>
        ) : joined.length === 0 ? (
          <p className="text-muted-foreground">{t(m("cluster.standby.noServer"))}</p>
        ) : allowed("cluster.panel_standby.create") ? (
          <div className="flex flex-wrap items-end gap-3">
            <Field label={t(m("cluster.panelStandby.server"))} className="min-w-56">
              {(control) => (
                <Select value={server} onValueChange={setServer}>
                  <SelectTrigger {...control}>
                    <SelectValue placeholder={t(m("cluster.moves.pickServer"))} />
                  </SelectTrigger>
                  <SelectContent>
                    {joined.map((s) => (
                      <SelectItem key={s.id} value={s.id}>
                        {s.spec.name}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              )}
            </Field>
            <Button variant="outline" disabled={server === ""} onClick={setUp}>
              {t(m("cluster.panelStandby.setUp"))}
            </Button>
          </div>
        ) : null}
      </CardContent>
      {changes.dialog}
      {change.dialog}
    </Card>
  );
}

/** Warm standbys of the cluster's servers, their failovers, and the standby panel. */
function StandbyView() {
  const intl = useIntl();
  const t = intl.formatMessage;
  const allowed = usePermission();
  const { pairs, isPending, isError, error, refetch } = useStandbys();
  const { servers } = useServers();
  const [adding, setAdding] = useState(false);
  const live = pairs.filter((p) => !p.deletedAt);
  return (
    <div className="flex flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex flex-col gap-1">
          <h1 className="font-semibold text-2xl">{t(m("cluster.standby.title"))}</h1>
          <p className="max-w-3xl text-muted-foreground text-sm">
            {t(m("cluster.standby.description"))}
          </p>
        </div>
        {!adding && allowed("cluster.standby.create") ? (
          <Button aria-expanded={false} onClick={() => setAdding(true)}>
            <Plus aria-hidden="true" />
            {t(m("cluster.standby.add"))}
          </Button>
        ) : null}
      </header>
      {adding ? (
        <Card>
          <CardHeader className="flex flex-row items-center justify-between gap-4">
            <CardTitle>{t(m("cluster.standby.add"))}</CardTitle>
            <Button
              variant="ghost"
              size="icon"
              aria-label={t(m("cluster.moves.cancel"))}
              onClick={() => setAdding(false)}
            >
              <X aria-hidden="true" />
            </Button>
          </CardHeader>
          <CardContent>
            <StandbyForm servers={servers} onAdded={() => setAdding(false)} />
          </CardContent>
        </Card>
      ) : null}
      {isPending ? (
        <Skeleton className="h-40" />
      ) : isError ? (
        <ErrorState
          title={t(m("cluster.standby.failed"))}
          error={error}
          onRetry={() => void refetch()}
        />
      ) : live.length === 0 ? (
        <EmptyState
          icon={ArchiveRestore}
          title={t(m("cluster.standby.empty"))}
          description={t(m("cluster.standby.emptyHelp"))}
        />
      ) : (
        <div className="grid gap-4 lg:grid-cols-2">
          {live.map((p) => (
            <PairCard key={p.id} pair={p} servers={servers} />
          ))}
        </div>
      )}
      <PanelStandbyCard servers={servers} />
    </div>
  );
}

/** /cluster/standby: standby pairs, failover and failback, and the standby panel. */
export default function StandbyScreen() {
  return <ClusterScreen>{() => <StandbyView />}</ClusterScreen>;
}
