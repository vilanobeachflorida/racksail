import { useQueryClient } from "@tanstack/react-query";
import { Route, Trash2 } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { newIdempotencyKey } from "@/app/screens/changes/api";
import { Button } from "@/design/components/ui/button";
import { ConfirmDialog } from "@/design/components/ui/confirm-dialog";
import { Alert } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState, StatusDot } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { toast } from "@/design/components/ui/toaster";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { useFormat } from "@/lib/format";
import type { ResourceContext } from "@/modules/types";
import {
  approveRoutes,
  type MeshNode,
  type MeshSpec,
  type MeshStatus,
  meshNodesKey,
  partsOf,
  removeMeshNode,
  useMeshNodes,
} from "./api";
import { HomeMessages } from "./catalog";
import { CopyButton, m } from "./parts";

/**
 * The devices of the mesh network as Headscale knows them: who they belong
 * to, their addresses, whether they are online, the networks they offer to
 * route and approving them, and removing a device.
 */
function Devices({ resource }: ResourceContext) {
  const intl = useIntl();
  const api = useApi();
  const format = useFormat();
  const allowed = usePermission();
  const queryClient = useQueryClient();
  const nodes = useMeshNodes();
  const { status } = partsOf<MeshSpec, MeshStatus>(resource);
  const [removing, setRemoving] = useState<MeshNode | null>(null);
  const [busy, setBusy] = useState<number | null>(null);
  const manage = allowed("home.mesh_user.keys");
  const refresh = () => void queryClient.invalidateQueries({ queryKey: meshNodesKey });
  const routes = async (node: MeshNode, next: string[]) => {
    setBusy(node.id);
    try {
      await approveRoutes(api, node.id, next, { idempotencyKey: newIdempotencyKey() });
      toast.success(
        intl.formatMessage(next.length > 0 ? m("home.mesh.approved") : m("home.mesh.routesTaken"), {
          name: node.name,
        }),
      );
      refresh();
    } catch (error) {
      toast.error(errorMessage(intl, error));
    } finally {
      setBusy(null);
    }
  };
  const join = status.url ? `tailscale up --login-server ${status.url}` : "";
  const list = nodes.data?.nodes ?? [];
  return (
    <div className="flex flex-col gap-4">
      {join ? (
        <div className="flex flex-col gap-1">
          <p className="text-sm">{intl.formatMessage(m("home.mesh.join"))}</p>
          <div className="flex items-center gap-1">
            <code className="rounded-md bg-muted px-2 py-1 font-mono text-xs">{join}</code>
            <CopyButton text={join} label={intl.formatMessage(m("home.once.copy"))} />
          </div>
        </div>
      ) : null}
      {nodes.isPending ? <Skeleton className="h-24 w-full" /> : null}
      {nodes.isError ? (
        <ErrorState
          title={intl.formatMessage(m("home.mesh.failed"))}
          error={nodes.error}
          onRetry={() => void nodes.refetch()}
        />
      ) : null}
      {nodes.data && !nodes.data.up ? (
        <Alert tone="warning">{intl.formatMessage(m("home.mesh.down"))}</Alert>
      ) : null}
      {nodes.data?.up && list.length === 0 ? (
        <EmptyState
          title={intl.formatMessage(m("home.mesh.none"))}
          description={intl.formatMessage(m("home.mesh.noneHelp"))}
        />
      ) : null}
      {list.length > 0 ? (
        <Table aria-label={intl.formatMessage(m("home.mesh.devices"))}>
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m("home.mesh.device"))}</TableHead>
              <TableHead>{intl.formatMessage(m("home.mesh.user"))}</TableHead>
              <TableHead>{intl.formatMessage(m("home.mesh.addresses"))}</TableHead>
              <TableHead>{intl.formatMessage(m("home.mesh.state"))}</TableHead>
              <TableHead>{intl.formatMessage(m("home.mesh.routes"))}</TableHead>
              {manage ? (
                <TableHead>
                  <span className="sr-only">{intl.formatMessage(m("home.mesh.actions"))}</span>
                </TableHead>
              ) : null}
            </TableRow>
          </TableHeader>
          <TableBody>
            {list.map((node) => {
              const offered = node.availableRoutes ?? [];
              const approved = node.approvedRoutes ?? [];
              const waiting = offered.filter((r) => !approved.includes(r));
              return (
                <TableRow key={node.id}>
                  <TableCell className="font-medium">{node.name}</TableCell>
                  <TableCell>{node.user ?? ""}</TableCell>
                  <TableCell className="font-mono text-xs">
                    {intl.formatList(node.addresses ?? [], { type: "unit" })}
                  </TableCell>
                  <TableCell>
                    <StatusDot
                      status={node.online ? "ok" : "off"}
                      label={
                        node.online
                          ? intl.formatMessage(m("home.mesh.online"))
                          : node.lastSeen
                            ? intl.formatMessage(m("home.peers.lastSeen"), {
                                when: format.relative(new Date(node.lastSeen)),
                              })
                            : intl.formatMessage(m("home.mesh.offline"))
                      }
                    />
                  </TableCell>
                  <TableCell className="text-xs">
                    {approved.length > 0 ? (
                      <p>
                        {intl.formatMessage(m("home.mesh.routesApproved"), {
                          routes: intl.formatList(approved, { type: "unit" }),
                        })}
                      </p>
                    ) : null}
                    {waiting.length > 0 ? (
                      <p className="text-muted-foreground">
                        {intl.formatMessage(m("home.mesh.routesOffered"), {
                          routes: intl.formatList(waiting, { type: "unit" }),
                        })}
                      </p>
                    ) : null}
                  </TableCell>
                  {manage ? (
                    <TableCell>
                      <div className="flex flex-wrap justify-end gap-1">
                        {waiting.length > 0 ? (
                          <Button
                            variant="outline"
                            size="sm"
                            busy={busy === node.id}
                            onClick={() => void routes(node, offered)}
                          >
                            <Route aria-hidden="true" />
                            {intl.formatMessage(m("home.mesh.approve"))}
                          </Button>
                        ) : null}
                        {approved.length > 0 ? (
                          <Button
                            variant="ghost"
                            size="sm"
                            busy={busy === node.id}
                            onClick={() => void routes(node, [])}
                          >
                            {intl.formatMessage(m("home.mesh.takeBack"))}
                          </Button>
                        ) : null}
                        <Button
                          aria-haspopup="dialog"
                          variant="ghost"
                          size="icon-sm"
                          aria-label={intl.formatMessage(m("home.mesh.remove"), {
                            name: node.name,
                          })}
                          onClick={() => setRemoving(node)}
                        >
                          <Trash2 aria-hidden="true" />
                        </Button>
                      </div>
                    </TableCell>
                  ) : null}
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
      ) : null}
      {removing ? (
        <ConfirmDialog
          open
          onOpenChange={(open) => {
            if (!open) {
              setRemoving(null);
            }
          }}
          title={intl.formatMessage(m("home.mesh.remove"), { name: removing.name })}
          description={intl.formatMessage(m("home.mesh.removeHelp"))}
          confirmLabel={intl.formatMessage(m("home.mesh.removeConfirm"))}
          onConfirm={async () => {
            try {
              await removeMeshNode(api, removing.id, { idempotencyKey: newIdempotencyKey() });
              toast.success(intl.formatMessage(m("home.mesh.removed"), { name: removing.name }));
              refresh();
            } catch (error) {
              toast.error(errorMessage(intl, error));
            }
          }}
        />
      ) : null}
    </div>
  );
}

export default function MeshDevicesTab(props: ResourceContext) {
  return (
    <HomeMessages>
      <Devices {...props} />
    </HomeMessages>
  );
}
