import { Link } from "@tanstack/react-router";
import { Settings2 } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { useInSettingsFrame } from "@/app/settings/frame";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Alert, Badge } from "@/design/components/ui/display";
import { Label } from "@/design/components/ui/field";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useFormat } from "@/lib/format";
import { cn } from "@/lib/utils";
import { type Role, roles, usePlacement, useRanking } from "../api";
import { m } from "../m";
import { ClusterScreen, PanelOnlyNote, refusalText } from "../parts";

/** Where the next account goes, how every server ranks for it, and the settings behind it. */
export function PlacementView() {
  const intl = useIntl();
  const t = intl.formatMessage;
  const format = useFormat();
  const allowed = usePermission();
  const [role, setRole] = useState<Role>("web");
  const ranking = useRanking(role);
  const { placement } = usePlacement();
  const settingsPath = placement
    ? `/cluster/placement/${encodeURIComponent(placement.id)}/edit`
    : "/cluster/placement/new";
  const policy = ranking.data?.policy;
  const inSettings = useInSettingsFrame();
  return (
    <div className="flex flex-col gap-6">
      <header
        className={cn(
          "flex flex-wrap items-start justify-between gap-4",
          inSettings && "justify-end empty:hidden",
        )}
      >
        {inSettings ? null : (
          <div className="flex flex-col gap-1">
            <h1 className="font-semibold text-2xl">{t(m("cluster.placement.title"))}</h1>
            <p className="text-muted-foreground text-sm">{t(m("cluster.placement.description"))}</p>
          </div>
        )}
        {allowed(placement ? "cluster.placement.update" : "cluster.placement.create") ? (
          <Button asChild variant="outline">
            <Link to={settingsPath}>
              <Settings2 aria-hidden="true" />
              {t(m("cluster.placement.settings"))}
            </Link>
          </Button>
        ) : null}
      </header>
      <div className="flex max-w-xs flex-col gap-2">
        <Label htmlFor="placement-role">{t(m("cluster.placement.role"))}</Label>
        <Select value={role} onValueChange={(v) => setRole(v as Role)}>
          <SelectTrigger id="placement-role">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {roles.map((r) => (
              <SelectItem key={r} value={r}>
                {t(m(`cluster.role.${r}`))}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      </div>
      {ranking.isPending ? (
        <Skeleton className="h-40" />
      ) : ranking.isError || !ranking.data ? (
        <ErrorState
          title={t(m("cluster.placement.failed"))}
          error={ranking.error}
          onRetry={() => void ranking.refetch()}
        />
      ) : (
        <>
          {ranking.data.next ? (
            <Alert
              tone="info"
              title={t(m("cluster.placement.next"), { name: ranking.data.next.name })}
            />
          ) : (
            <Alert tone="warning" title={t(m("cluster.placement.none"))}>
              {ranking.data.servers?.[0]
                ? t(m("cluster.placement.noneWhy"), {
                    name: ranking.data.servers[0].name,
                    reason: refusalText(intl, ranking.data.servers[0].refusal),
                  })
                : t(m("cluster.placement.noServer"))}
            </Alert>
          )}
          {ranking.data.servers?.some((r) => r.server) ? (
            <PanelOnlyNote
              title={t(m("cluster.panelOnly.placement"), { role })}
              items={ranking.data.panelOnly ?? []}
            />
          ) : null}
          {policy ? (
            <Card>
              <CardHeader>
                <CardTitle>{t(m("cluster.placement.policy"))}</CardTitle>
              </CardHeader>
              <CardContent>
                <dl className="grid grid-cols-[max-content_1fr] gap-x-4 gap-y-2 text-sm">
                  <dt className="text-muted-foreground">{t(m("cluster.placement.strategy"))}</dt>
                  <dd>
                    {policy.strategy === "packed"
                      ? t(m("cluster.placement.packed"))
                      : t(m("cluster.placement.balanced"))}
                  </dd>
                  <dt className="text-muted-foreground">{t(m("cluster.placement.reserves"))}</dt>
                  <dd>
                    {t(m("cluster.placement.reservesValue"), {
                      memory: policy.memoryReserve ?? 0,
                      disk: policy.diskReserve ?? 0,
                    })}
                  </dd>
                  <dt className="text-muted-foreground">{t(m("cluster.placement.panel"))}</dt>
                  <dd>
                    {policy.includePanel
                      ? t(m("cluster.placement.panelYes"))
                      : t(m("cluster.placement.panelNo"))}
                  </dd>
                </dl>
              </CardContent>
            </Card>
          ) : null}
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{t(m("cluster.servers.name"))}</TableHead>
                <TableHead>{t(m("cluster.placement.fit"))}</TableHead>
                <TableHead>{t(m("cluster.servers.accounts"))}</TableHead>
                <TableHead>{t(m("cluster.placement.why"))}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {(ranking.data.servers ?? []).map((r) => (
                <TableRow key={r.server ?? "panel"}>
                  <TableCell>
                    <div className="flex items-center gap-2">
                      {r.server ? (
                        <Link
                          className="font-medium underline-offset-4 hover:underline"
                          to={`/cluster/servers/${encodeURIComponent(r.server)}`}
                        >
                          {r.name}
                        </Link>
                      ) : (
                        <span className="font-medium">{r.name}</span>
                      )}
                      {r.panel ? (
                        <Badge variant="outline">{t(m("cluster.placement.panelServer"))}</Badge>
                      ) : null}
                    </div>
                  </TableCell>
                  <TableCell>
                    {r.eligible ? (
                      // The score ranks servers; it isn't a status, so it
                      // takes no status color.
                      <span className="tabular-nums">{format.percent(r.score, 0)}</span>
                    ) : (
                      <Badge variant="neutral">{t(m("cluster.placement.ineligible"))}</Badge>
                    )}
                  </TableCell>
                  <TableCell className="tabular-nums">{r.accounts}</TableCell>
                  <TableCell className="text-muted-foreground text-xs">
                    {refusalText(intl, r.refusal)}
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </>
      )}
    </div>
  );
}

/** /cluster/placement: where new accounts go. */
export default function PlacementScreen() {
  return <ClusterScreen>{() => <PlacementView />}</ClusterScreen>;
}
