import { Plus } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { kinds, type RouteSpec, type RouteStatus } from "../api";
import { useNetworkChanges } from "../changes";
import { useInventory } from "../hooks";
import { withNetworkMessages } from "../i18n";
import { LoadFailed, NetworkScreen } from "../layout";
import { Mono, ResourcePhase, RowActions, Section } from "../parts";
import { useTypedList } from "../resources";
import { m } from "../text";

/** How a default route's destination is written. */
const defaults = ["default", "0.0.0.0/0", "::/0"];

/** Where a route goes: its destination, or everywhere for a default route. */
function Destination({ destination }: { destination: string | undefined }) {
  const intl = useIntl();
  return !destination || defaults.includes(destination) ? (
    <span>{intl.formatMessage(m("network.routing.default"))}</span>
  ) : (
    <Mono className="text-sm">{destination}</Mono>
  );
}

/** The routes the kernel uses now, in every routing table. */
function RoutesInUse() {
  const intl = useIntl();
  const inventory = useInventory();
  if (inventory.isPending) {
    return <Skeleton className="h-32 w-full" />;
  }
  if (inventory.isError) {
    return <LoadFailed error={inventory.error} onRetry={() => void inventory.refetch()} />;
  }
  const routes = inventory.data.routes ?? [];
  if (routes.length === 0) {
    return (
      <EmptyState
        title={intl.formatMessage(m("network.routing.no_routes"))}
        description={intl.formatMessage(m("network.routing.no_routes_description"))}
      />
    );
  }
  return (
    <Table aria-labelledby="network-routes-now">
      <TableHeader>
        <TableRow>
          <TableHead>{intl.formatMessage(m("network.routing.destination"))}</TableHead>
          <TableHead>{intl.formatMessage(m("network.routing.gateway"))}</TableHead>
          <TableHead>{intl.formatMessage(m("network.routing.interface"))}</TableHead>
          <TableHead>{intl.formatMessage(m("network.routing.metric"))}</TableHead>
          <TableHead>{intl.formatMessage(m("network.routing.table"))}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {routes.map((r) => (
          <TableRow
            key={`${r.table ?? 254}-${r.destination}-${r.gateway ?? ""}-${r.interface ?? ""}-${r.metric ?? 0}`}
          >
            <TableCell>
              <Destination destination={r.destination} />
            </TableCell>
            <TableCell>
              {r.gateway ? (
                <Mono>{r.gateway}</Mono>
              ) : (
                <span className="text-muted-foreground">
                  {intl.formatMessage(m("network.routing.direct"))}
                </span>
              )}
            </TableCell>
            <TableCell>
              {r.interface ? <Mono className="whitespace-nowrap">{r.interface}</Mono> : null}
            </TableCell>
            <TableCell className="tabular-nums">{r.metric ?? 0}</TableCell>
            <TableCell>
              {intl.formatMessage(m("network.routing.table_name"), {
                table: r.table ? String(r.table) : "main",
              })}
            </TableCell>
          </TableRow>
        ))}
      </TableBody>
    </Table>
  );
}

/** /routing: gateways and routes Racksail configures, with policy routing, and the routes in use. */
function RoutingScreen() {
  const intl = useIntl();
  const allowed = usePermission();
  const changes = useNetworkChanges();
  const routes = useTypedList<RouteSpec, RouteStatus>(kinds.route);
  const kind = routes.kind;
  return (
    <NetworkScreen
      title={m("network.routing.title")}
      description={m("network.routing.description")}
      kind={kinds.route}
      actions={
        kind && allowed("network.route.create") ? (
          <Button aria-haspopup="dialog" onClick={() => changes.start({ type: "edit", kind })}>
            <Plus aria-hidden="true" />
            {intl.formatMessage(m("network.routing.add"))}
          </Button>
        ) : null
      }
    >
      <Section
        id="network-routes"
        title={intl.formatMessage(m("network.routing.configured"))}
        description={intl.formatMessage(m("network.routing.configured_description"))}
      >
        {routes.error ? (
          <LoadFailed error={routes.error} onRetry={() => void routes.refetch()} />
        ) : !routes.items ? (
          <Skeleton className="h-24 w-full" />
        ) : routes.items.length === 0 ? (
          <EmptyState
            title={intl.formatMessage(m("network.routing.none"))}
            description={intl.formatMessage(m("network.routing.none_description"))}
          />
        ) : (
          <Table aria-labelledby="network-routes">
            <TableHeader>
              <TableRow>
                <TableHead>{intl.formatMessage(m("network.routing.destination"))}</TableHead>
                <TableHead>{intl.formatMessage(m("network.routing.gateway"))}</TableHead>
                <TableHead>{intl.formatMessage(m("network.routing.from"))}</TableHead>
                <TableHead>{intl.formatMessage(m("network.routing.metric"))}</TableHead>
                <TableHead>{intl.formatMessage(m("network.state"))}</TableHead>
                <TableHead>
                  <span className="sr-only">{intl.formatMessage(m("network.actions"))}</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {routes.items.map((r) => (
                <TableRow key={r.id}>
                  <TableCell>
                    <Destination destination={r.spec.destination} />
                  </TableCell>
                  <TableCell>
                    <div className="flex flex-col gap-0.5">
                      <Mono className="text-sm">{r.spec.gateway}</Mono>
                      <span className="text-muted-foreground text-xs">
                        {intl.formatMessage(
                          m(r.spec.onLink ? "network.routing.via_on_link" : "network.routing.via"),
                          { interface: r.spec.interface },
                        )}
                      </span>
                    </div>
                  </TableCell>
                  <TableCell>
                    {r.spec.source ? (
                      <div className="flex flex-col gap-0.5">
                        <Mono>{r.spec.source}</Mono>
                        {r.status?.table ? (
                          <span className="text-muted-foreground text-xs">
                            {intl.formatMessage(m("network.routing.table_name"), {
                              table: String(r.status.table),
                            })}
                          </span>
                        ) : null}
                      </div>
                    ) : (
                      <span className="text-muted-foreground">
                        {intl.formatMessage(m("network.routing.any_source"))}
                      </span>
                    )}
                  </TableCell>
                  <TableCell className="tabular-nums">{r.spec.metric ?? 0}</TableCell>
                  <TableCell>
                    <ResourcePhase resource={r} />
                  </TableCell>
                  <TableCell className="text-end">
                    <RowActions
                      name={r.spec.destination || r.spec.gateway}
                      canEdit={allowed("network.route.update")}
                      canDelete={allowed("network.route.delete")}
                      onEdit={() => kind && changes.start({ type: "edit", kind, resource: r })}
                      onDelete={() => kind && changes.start({ type: "delete", kind, resource: r })}
                    />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </Section>
      <Section
        id="network-routes-now"
        title={intl.formatMessage(m("network.routing.now"))}
        description={intl.formatMessage(m("network.routing.now_description"))}
      >
        <RoutesInUse />
      </Section>
      {changes.dialog}
    </NetworkScreen>
  );
}

export default withNetworkMessages(RoutingScreen);
