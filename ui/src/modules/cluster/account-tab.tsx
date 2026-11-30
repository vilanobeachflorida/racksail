import { Link } from "@tanstack/react-router";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Skeleton } from "@/design/components/ui/skeleton";
import type { ResourceContext } from "../types";
import { serverName, useMoves, useServers } from "./api";
import { ClusterMessages } from "./i18n";
import { m } from "./m";
import { MoveForm } from "./move-form";
import { PanelOnlyNote, StageBadge, usePanelOnly } from "./parts";

/** Which server of the cluster an account runs on, and moving it to another. */
function AccountServer({ resource }: ResourceContext) {
  const intl = useIntl();
  const t = intl.formatMessage;
  const allowed = usePermission();
  const { servers, isPending } = useServers();
  const { moves } = useMoves();
  const panelOnly = usePanelOnly();
  const panel = t(m("cluster.moves.panel"));
  const moving = moves.find(
    (mv) => !mv.deletedAt && mv.spec.account === resource.id && mv.status?.stage !== "finished",
  );
  if (isPending) {
    return <Skeleton className="h-32 w-full" />;
  }
  return (
    <div className="flex flex-col gap-4">
      <Card>
        <CardHeader>
          <CardTitle>{t(m("cluster.account.title"))}</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-3 text-sm">
          <p>
            {t(m("cluster.account.runsOn"), {
              server: serverName(servers, resource.server, panel),
            })}
          </p>
          {resource.server ? (
            <PanelOnlyNote
              title={t(m("cluster.panelOnly.account"), {
                name: serverName(servers, resource.server, panel),
              })}
              items={panelOnly}
            />
          ) : null}
          {moving ? (
            <div className="flex flex-wrap items-center gap-2">
              <span>
                {t(m("cluster.account.moving"), {
                  server: serverName(servers, moving.spec.to, panel),
                })}
              </span>
              <StageBadge stage={moving.status?.stage} />
              <Link to="/cluster/moves" className="underline-offset-4 hover:underline">
                {t(m("cluster.account.openMoves"))}
              </Link>
            </div>
          ) : null}
        </CardContent>
      </Card>
      {!moving && allowed("cluster.move.create") ? (
        <Card>
          <CardHeader>
            <CardTitle>{t(m("cluster.account.move"))}</CardTitle>
          </CardHeader>
          <CardContent>
            <MoveForm
              account={resource.id}
              {...(resource.server ? { from: resource.server } : {})}
              servers={servers}
            />
          </CardContent>
        </Card>
      ) : null}
    </div>
  );
}

/** The Server tab on an account, once the module's words have loaded. */
export default function AccountServerTab(props: ResourceContext) {
  return (
    <ClusterMessages fallback={<Skeleton className="h-32 w-full" />}>
      <AccountServer {...props} />
    </ClusterMessages>
  );
}
