import { ArrowRight, Plus, Truck, X } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { useAccountNames } from "@/app/identity/grants";
import { usePermission } from "@/app/modules";
import { useResourceChanges } from "@/app/screens/resources/actions";
import { When } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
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
import { asResource, type Move, serverName, useMoves, useServers } from "../api";
import { m } from "../m";
import { MoveForm } from "../move-form";
import { ClusterScreen, StageBadge } from "../parts";

/** The actions a move offers at its stage, in the order it takes them. */
function nextActions(mv: Move): string[] {
  switch (mv.status?.stage) {
    case "copying":
    case "cutting-over":
      return [];
    case "ready":
    case "failed":
      return ["sync", "cutover"];
    case "cut-over":
      return ["finish"];
    default:
      return [];
  }
}

/** Accounts moving between the cluster's servers, how far each got and what comes next. */
function Moves() {
  const intl = useIntl();
  const t = intl.formatMessage;
  const format = useFormat();
  const allowed = usePermission();
  const { kind, moves, isPending, isError, error, refetch } = useMoves();
  const { servers } = useServers();
  const accounts = useAccountNames();
  const changes = useResourceChanges();
  const [starting, setStarting] = useState(false);
  const live = moves.filter((mv) => !mv.deletedAt);
  const panel = t(m("cluster.moves.panel"));
  const run = (mv: Move, action: string) => {
    const a = kind?.actions?.find((x) => x.name === action);
    if (kind && a) {
      changes.launch({ kind, resources: [asResource(mv)], action: a });
    }
  };
  return (
    <div className="flex flex-col gap-6">
      <header className="flex flex-wrap items-start justify-between gap-4">
        <div className="flex flex-col gap-1">
          <h1 className="font-semibold text-2xl">{t(m("cluster.moves.title"))}</h1>
          <p className="max-w-3xl text-muted-foreground text-sm">
            {t(m("cluster.moves.description"))}
          </p>
        </div>
        {!starting && allowed("cluster.move.create") ? (
          <Button aria-expanded={false} onClick={() => setStarting(true)}>
            <Plus aria-hidden="true" />
            {t(m("cluster.moves.start"))}
          </Button>
        ) : null}
      </header>
      {starting ? (
        <Card>
          <CardHeader className="flex flex-row items-center justify-between gap-4">
            <CardTitle>{t(m("cluster.moves.start"))}</CardTitle>
            <Button
              variant="ghost"
              size="icon"
              aria-label={t(m("cluster.moves.cancel"))}
              onClick={() => setStarting(false)}
            >
              <X aria-hidden="true" />
            </Button>
          </CardHeader>
          <CardContent>
            <MoveForm accounts={accounts} servers={servers} onStarted={() => setStarting(false)} />
          </CardContent>
        </Card>
      ) : null}
      {changes.dialog}
      {isPending ? (
        <Skeleton className="h-40" />
      ) : isError ? (
        <ErrorState
          title={t(m("cluster.moves.failed"))}
          error={error}
          onRetry={() => void refetch()}
        />
      ) : live.length === 0 ? (
        <EmptyState
          icon={Truck}
          title={t(m("cluster.moves.empty"))}
          description={t(m("cluster.moves.emptyHelp"))}
        />
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{t(m("cluster.moves.account"))}</TableHead>
              <TableHead>{t(m("cluster.moves.servers"))}</TableHead>
              <TableHead>{t(m("cluster.moves.stage"))}</TableHead>
              <TableHead>{t(m("cluster.moves.copies"))}</TableHead>
              <TableHead>{t(m("cluster.moves.lastCopy"))}</TableHead>
              <TableHead>
                <span className="sr-only">{t(m("cluster.moves.actions"))}</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {live.map((mv) => {
              const st = mv.status;
              return (
                <TableRow key={mv.id}>
                  <TableCell className="font-medium">
                    {accounts.get(mv.spec.account) ?? mv.spec.account}
                  </TableCell>
                  <TableCell>
                    <span className="inline-flex items-center gap-2 text-sm">
                      <span>{serverName(servers, st?.from, panel)}</span>
                      <ArrowRight aria-hidden="true" className="size-3" />
                      <span>{serverName(servers, mv.spec.to, panel)}</span>
                    </span>
                  </TableCell>
                  <TableCell>
                    <div className="flex flex-col gap-1">
                      <StageBadge stage={st?.stage} />
                      {st?.stage === "failed" && st.error ? (
                        <span className="max-w-xs text-muted-foreground text-xs">{st.error}</span>
                      ) : null}
                      {st?.stage === "ready" && mv.spec.cutover !== "auto" ? (
                        <span className="text-muted-foreground text-xs">
                          {t(m("cluster.moves.waiting"))}
                        </span>
                      ) : null}
                    </div>
                  </TableCell>
                  <TableCell className="tabular-nums">
                    {st?.copies ?? 0}
                    {st?.bytes ? (
                      <span className="block text-muted-foreground text-xs">
                        {t(m("cluster.moves.bytes"), { size: format.bytes(st.bytes) })}
                      </span>
                    ) : null}
                  </TableCell>
                  <TableCell>
                    <When time={st?.lastCopy} />
                  </TableCell>
                  <TableCell>
                    <div className="flex flex-wrap justify-end gap-2">
                      {nextActions(mv)
                        .filter((a) => allowed(`cluster.move.${a}`))
                        .map((a) => (
                          <Button key={a} variant="outline" size="sm" onClick={() => run(mv, a)}>
                            {t(m(`cluster.moves.action.${a as "sync" | "cutover" | "finish"}`))}
                          </Button>
                        ))}
                      {kind && allowed("cluster.move.delete") ? (
                        <Button
                          aria-haspopup="dialog"
                          variant="ghost"
                          size="sm"
                          onClick={() => changes.launch({ kind, resources: [asResource(mv)] })}
                        >
                          {t(m("cluster.moves.remove"))}
                        </Button>
                      ) : null}
                    </div>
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

/** /cluster/moves: accounts moving between servers. */
export default function MovesScreen() {
  return <ClusterScreen>{() => <Moves />}</ClusterScreen>;
}
