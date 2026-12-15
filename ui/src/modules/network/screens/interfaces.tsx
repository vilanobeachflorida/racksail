import { Link } from "@tanstack/react-router";
import { Pencil, Plus, Settings2 } from "lucide-react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { resourcePath } from "@/app/screens/resources/kinds";
import { Button } from "@/design/components/ui/button";
import { Badge } from "@/design/components/ui/display";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, type Status, StatusDot } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import {
  type BridgeSpec,
  type BridgeStatus,
  type InterfaceSpec,
  type InterfaceStatus,
  type InventoryInterface,
  kinds,
  type SettingsSpec,
  type SettingsStatus,
} from "../api";
import { useNetworkChanges } from "../changes";
import { useInventory } from "../hooks";
import { withNetworkMessages } from "../i18n";
import { LoadFailed, NetworkScreen } from "../layout";
import { Mono, ResourcePhase, RoleBadge, RowActions, Section, Values } from "../parts";
import { useTypedList } from "../resources";
import { m } from "../text";

/** Whether an interface is up, has a link, or neither. */
function linkState(iface: InventoryInterface): { status: Status; state: string } {
  if (!iface.up) {
    return { status: "off", state: "down" };
  }
  return iface.carrier ? { status: "ok", state: "up" } : { status: "warning", state: "no_carrier" };
}

/** The server's interfaces as they are, with their addresses and what configures them. */
function Inventory({ onConfigure }: { onConfigure: (iface: InventoryInterface) => void }) {
  const intl = useIntl();
  const allowed = usePermission();
  const inventory = useInventory();
  const interfaces = useTypedList<InterfaceSpec, InterfaceStatus>(kinds.interface);
  const bridges = useTypedList<BridgeSpec, BridgeStatus>(kinds.bridge);
  if (inventory.isPending) {
    return <Skeleton className="h-48 w-full" />;
  }
  if (inventory.isError) {
    return <LoadFailed error={inventory.error} onRetry={() => void inventory.refetch()} />;
  }
  const rows = (inventory.data.interfaces ?? []).filter(
    (i) => i.type !== "loopback" && i.name !== "lo",
  );
  const configuredBy = (iface: InventoryInterface) => {
    if (!iface.resource) {
      return null;
    }
    const own = interfaces.items?.find((r) => r.id === iface.resource);
    if (own && interfaces.kind) {
      return { path: resourcePath(interfaces.kind, own.id) };
    }
    const bridge = bridges.items?.find((r) => r.id === iface.resource);
    return bridge && bridges.kind ? { path: resourcePath(bridges.kind, bridge.id) } : null;
  };
  return (
    <Table aria-labelledby="network-interfaces">
      <TableHeader>
        <TableRow>
          <TableHead>{intl.formatMessage(m("network.interfaces.name"))}</TableHead>
          <TableHead>{intl.formatMessage(m("network.interfaces.state"))}</TableHead>
          <TableHead>{intl.formatMessage(m("network.interfaces.addresses"))}</TableHead>
          <TableHead>{intl.formatMessage(m("network.interfaces.hardware"))}</TableHead>
          <TableHead>{intl.formatMessage(m("network.interfaces.configured_by"))}</TableHead>
          <TableHead>
            <span className="sr-only">{intl.formatMessage(m("network.actions"))}</span>
          </TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {rows.map((iface) => {
          const link = linkState(iface);
          const by = configuredBy(iface);
          return (
            <TableRow key={iface.name}>
              <TableCell>
                <div className="flex flex-col gap-1">
                  <Mono className="whitespace-nowrap font-medium text-sm">{iface.name}</Mono>
                  <span className="text-muted-foreground text-xs">
                    {iface.master
                      ? intl.formatMessage(m("network.interfaces.member_of"), {
                          type: intl.formatMessage(m("network.link_type"), { type: iface.type }),
                          master: iface.master,
                        })
                      : intl.formatMessage(m("network.link_type"), { type: iface.type })}
                  </span>
                </div>
              </TableCell>
              <TableCell>
                <StatusDot
                  status={link.status}
                  label={intl.formatMessage(m("network.interfaces.link"), { state: link.state })}
                />
              </TableCell>
              <TableCell>
                {iface.addresses?.length ? (
                  <ul className="flex flex-col gap-1">
                    {iface.addresses.map((a) => (
                      <li key={a.cidr} className="flex flex-wrap items-center gap-2">
                        <Mono>{a.cidr}</Mono>
                        {a.role ? <RoleBadge role={a.role} /> : null}
                        {a.dynamic ? (
                          <Badge variant="outline">
                            {intl.formatMessage(m("network.interfaces.dynamic"))}
                          </Badge>
                        ) : null}
                      </li>
                    ))}
                  </ul>
                ) : (
                  <span className="text-muted-foreground">
                    {intl.formatMessage(m("network.value.none"))}
                  </span>
                )}
              </TableCell>
              <TableCell className="text-muted-foreground text-xs">
                <div className="flex flex-col gap-0.5">
                  {iface.mac ? <Mono className="whitespace-nowrap">{iface.mac}</Mono> : null}
                  <span>
                    {iface.speedMbps
                      ? intl.formatMessage(m("network.interfaces.speed"), {
                          speed: iface.speedMbps,
                          mtu: iface.mtu,
                        })
                      : intl.formatMessage(m("network.interfaces.mtu"), { mtu: iface.mtu })}
                  </span>
                </div>
              </TableCell>
              <TableCell>
                <div className="flex flex-col items-start gap-1">
                  {by ? (
                    <Link
                      to={by.path}
                      className="text-primary text-sm underline-offset-4 hover:underline focus-visible:focus-ring"
                    >
                      {intl.formatMessage(m("network.interfaces.by_racksail"))}
                    </Link>
                  ) : iface.networkFile ? (
                    <Mono>{iface.networkFile}</Mono>
                  ) : (
                    <span className="text-muted-foreground">
                      {intl.formatMessage(m("network.interfaces.unmanaged"))}
                    </span>
                  )}
                  {iface.shadowed ? (
                    <Badge variant="warning">
                      {intl.formatMessage(m("network.interfaces.shadowed"), {
                        file: iface.networkFile ?? "",
                      })}
                    </Badge>
                  ) : null}
                </div>
              </TableCell>
              <TableCell className="text-end">
                {!iface.resource && !iface.master && allowed("network.interface.create") ? (
                  <Button variant="outline" size="sm" onClick={() => onConfigure(iface)}>
                    <Settings2 aria-hidden="true" />
                    {intl.formatMessage(m("network.interfaces.configure"))}
                  </Button>
                ) : null}
              </TableCell>
            </TableRow>
          );
        })}
      </TableBody>
    </Table>
  );
}

/**
 * What an interface asks DHCP for once Racksail configures it: what DHCP
 * gives it now. IPv6 from router advertisements needs no DHCP of its own.
 */
function dhcpOf(iface: InventoryInterface): "none" | "ipv4" | "both" {
  const dynamic = (iface.addresses ?? []).filter((a) => a.dynamic && a.scope !== "link");
  const v4 = dynamic.some((a) => !a.cidr.includes(":"));
  const v6 = dynamic.some((a) => a.cidr.includes(":"));
  if (v4 && v6) {
    return "both";
  }
  return v4 ? "ipv4" : "none";
}

/**
 * A new NAT bridge's settings: the first free rsbr name and, as bridges
 * made for VMs and containers get, the first free network from 10.64.0.0/24.
 */
function nextBridge(bridges: readonly { spec: BridgeSpec }[] | undefined): Partial<BridgeSpec> {
  const names = new Set((bridges ?? []).map((b) => b.spec.name));
  const subnets = new Set((bridges ?? []).flatMap((b) => b.spec.subnets ?? []));
  let n = 0;
  while (names.has(`rsbr${n}`)) {
    n += 1;
  }
  let s = 0;
  while (subnets.has(`10.64.${s}.0/24`) && s < 255) {
    s += 1;
  }
  return { name: `rsbr${n}`, mode: "nat", subnets: [`10.64.${s}.0/24`] };
}

/** What an interface is made of: a bond's members, a VLAN's parent and number, or a card's MAC address. */
function interfaceDetail(spec: InterfaceSpec): string[] {
  if (spec.type === "bond") {
    return spec.members ?? [];
  }
  if (spec.type === "vlan") {
    return spec.parent ? [`${spec.parent}.${spec.vlan ?? ""}`] : [];
  }
  return spec.mac ? [spec.mac] : [];
}

/** / of the module: the server's interfaces, the ones Racksail configures, and its bridges. */
function InterfacesScreen() {
  const intl = useIntl();
  const allowed = usePermission();
  const changes = useNetworkChanges();
  const settings = useTypedList<SettingsSpec, SettingsStatus>(kinds.settings);
  const interfaces = useTypedList<InterfaceSpec, InterfaceStatus>(kinds.interface);
  const bridges = useTypedList<BridgeSpec, BridgeStatus>(kinds.bridge);
  const inventory = useInventory();
  const own = settings.items?.[0];
  const ifaceKind = interfaces.kind;
  const bridgeKind = bridges.kind;
  return (
    <NetworkScreen
      title={m("network.interfaces.title")}
      description={m("network.interfaces.description")}
      kind={kinds.interface}
      actions={
        ifaceKind && allowed("network.interface.create") ? (
          <>
            <Button
              aria-haspopup="dialog"
              variant="outline"
              onClick={() =>
                changes.start({
                  type: "edit",
                  kind: ifaceKind,
                  initial: { type: "bond", name: "bond0" },
                })
              }
            >
              <Plus aria-hidden="true" />
              {intl.formatMessage(m("network.interfaces.add_bond"))}
            </Button>
            <Button
              aria-haspopup="dialog"
              variant="outline"
              onClick={() =>
                changes.start({ type: "edit", kind: ifaceKind, initial: { type: "vlan" } })
              }
            >
              <Plus aria-hidden="true" />
              {intl.formatMessage(m("network.interfaces.add_vlan"))}
            </Button>
          </>
        ) : null
      }
    >
      <Section
        id="network-name"
        title={intl.formatMessage(m("network.name_section.title"))}
        description={intl.formatMessage(m("network.name_section.description"))}
        actions={
          own && settings.kind && allowed("network.settings.update") ? (
            <Button
              variant="outline"
              size="sm"
              onClick={() =>
                settings.kind && changes.start({ type: "edit", kind: settings.kind, resource: own })
              }
            >
              <Pencil aria-hidden="true" />
              {intl.formatMessage(m("network.change"))}
            </Button>
          ) : null
        }
      >
        <dl className="grid gap-x-6 gap-y-2 sm:grid-cols-[max-content_1fr]">
          <dt className="text-muted-foreground text-sm">
            {intl.formatMessage(m("network.name_section.hostname"))}
          </dt>
          <dd>
            <Mono className="text-sm">{inventory.data?.hostname ?? own?.spec.hostname ?? ""}</Mono>
          </dd>
          <dt className="text-muted-foreground text-sm">
            {intl.formatMessage(m("network.name_section.fqdn"))}
          </dt>
          <dd>
            {inventory.data?.fqdn || own?.status?.fqdn ? (
              <Mono className="text-sm">{inventory.data?.fqdn || own?.status?.fqdn}</Mono>
            ) : (
              <span className="text-muted-foreground text-sm">
                {intl.formatMessage(m("network.name_section.no_fqdn"))}
              </span>
            )}
          </dd>
        </dl>
      </Section>
      <Section
        id="network-interfaces"
        title={intl.formatMessage(m("network.interfaces.now"))}
        description={intl.formatMessage(m("network.interfaces.now_description"))}
      >
        <Inventory
          onConfigure={(iface) =>
            ifaceKind &&
            changes.start({
              type: "edit",
              kind: ifaceKind,
              // The panel takes over the addresses and gateways the interface
              // has, which the preview lists; what DHCP gave comes back if it
              // keeps asking.
              initial: { name: iface.name, type: "ethernet", dhcp: dhcpOf(iface) },
            })
          }
        />
      </Section>
      <Section
        id="network-configured"
        title={intl.formatMessage(m("network.interfaces.configured"))}
        description={intl.formatMessage(m("network.interfaces.configured_description"))}
      >
        {interfaces.error ? (
          <LoadFailed error={interfaces.error} onRetry={() => void interfaces.refetch()} />
        ) : !interfaces.items ? (
          <Skeleton className="h-24 w-full" />
        ) : interfaces.items.length === 0 ? (
          <EmptyState
            title={intl.formatMessage(m("network.interfaces.none"))}
            description={intl.formatMessage(m("network.interfaces.none_description"))}
          />
        ) : (
          <Table aria-labelledby="network-configured">
            <TableHeader>
              <TableRow>
                <TableHead>{intl.formatMessage(m("network.interfaces.name"))}</TableHead>
                <TableHead>{intl.formatMessage(m("network.interfaces.type"))}</TableHead>
                <TableHead>{intl.formatMessage(m("network.interfaces.made_of"))}</TableHead>
                <TableHead>{intl.formatMessage(m("network.interfaces.dhcp"))}</TableHead>
                <TableHead>{intl.formatMessage(m("network.state"))}</TableHead>
                <TableHead>
                  <span className="sr-only">{intl.formatMessage(m("network.actions"))}</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {interfaces.items.map((r) => (
                <TableRow key={r.id}>
                  <TableCell>
                    <Mono className="whitespace-nowrap font-medium text-sm">{r.spec.name}</Mono>
                  </TableCell>
                  <TableCell>
                    {intl.formatMessage(m("network.interface_type"), { type: r.spec.type })}
                  </TableCell>
                  <TableCell>
                    <Values values={interfaceDetail(r.spec)} />
                  </TableCell>
                  <TableCell>
                    {intl.formatMessage(m("network.dhcp"), { dhcp: r.spec.dhcp ?? "none" })}
                  </TableCell>
                  <TableCell>
                    <ResourcePhase resource={r} />
                  </TableCell>
                  <TableCell className="text-end">
                    <RowActions
                      name={r.spec.name}
                      canEdit={allowed("network.interface.update")}
                      canDelete={allowed("network.interface.delete")}
                      onEdit={() =>
                        ifaceKind && changes.start({ type: "edit", kind: ifaceKind, resource: r })
                      }
                      onDelete={() =>
                        ifaceKind && changes.start({ type: "delete", kind: ifaceKind, resource: r })
                      }
                    />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </Section>
      <Section
        id="network-bridges"
        title={intl.formatMessage(m("network.bridges.title"))}
        description={intl.formatMessage(m("network.bridges.description"))}
        actions={
          bridgeKind && allowed("network.bridge.create") ? (
            <Button
              aria-haspopup="dialog"
              variant="outline"
              size="sm"
              onClick={() =>
                changes.start({
                  type: "edit",
                  kind: bridgeKind,
                  initial: nextBridge(bridges.items),
                })
              }
            >
              <Plus aria-hidden="true" />
              {intl.formatMessage(m("network.bridges.add"))}
            </Button>
          ) : null
        }
      >
        {bridges.error ? (
          <LoadFailed error={bridges.error} onRetry={() => void bridges.refetch()} />
        ) : !bridges.items ? (
          <Skeleton className="h-24 w-full" />
        ) : bridges.items.length === 0 ? (
          <EmptyState
            title={intl.formatMessage(m("network.bridges.none"))}
            description={intl.formatMessage(m("network.bridges.none_description"))}
          />
        ) : (
          <Table aria-labelledby="network-bridges">
            <TableHeader>
              <TableRow>
                <TableHead>{intl.formatMessage(m("network.interfaces.name"))}</TableHead>
                <TableHead>{intl.formatMessage(m("network.bridges.mode"))}</TableHead>
                <TableHead>{intl.formatMessage(m("network.bridges.networks"))}</TableHead>
                <TableHead>{intl.formatMessage(m("network.bridges.users"))}</TableHead>
                <TableHead>{intl.formatMessage(m("network.state"))}</TableHead>
                <TableHead>
                  <span className="sr-only">{intl.formatMessage(m("network.actions"))}</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {bridges.items.map((r) => (
                <TableRow key={r.id}>
                  <TableCell>
                    <div className="flex flex-col gap-1">
                      <Mono className="whitespace-nowrap font-medium text-sm">{r.spec.name}</Mono>
                      {r.spec.auto ? (
                        <span className="text-muted-foreground text-xs">
                          {intl.formatMessage(m("network.bridges.auto"))}
                        </span>
                      ) : null}
                    </div>
                  </TableCell>
                  <TableCell>
                    {intl.formatMessage(m("network.bridge_mode"), { mode: r.spec.mode })}
                    {r.spec.uplink ? (
                      <span className="block text-muted-foreground text-xs">
                        {intl.formatMessage(m("network.bridges.uplink"), { uplink: r.spec.uplink })}
                      </span>
                    ) : null}
                  </TableCell>
                  <TableCell>
                    <Values values={r.spec.subnets} />
                  </TableCell>
                  <TableCell>
                    {intl.formatMessage(m("network.bridges.user_count"), {
                      count: r.spec.users?.length ?? 0,
                    })}
                  </TableCell>
                  <TableCell>
                    <ResourcePhase resource={r} />
                  </TableCell>
                  <TableCell className="text-end">
                    <RowActions
                      name={r.spec.name}
                      canEdit={allowed("network.bridge.update")}
                      canDelete={allowed("network.bridge.delete") && !r.spec.users?.length}
                      onEdit={() =>
                        bridgeKind && changes.start({ type: "edit", kind: bridgeKind, resource: r })
                      }
                      onDelete={() =>
                        bridgeKind &&
                        changes.start({ type: "delete", kind: bridgeKind, resource: r })
                      }
                    />
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        )}
      </Section>
      {changes.dialog}
    </NetworkScreen>
  );
}

export default withNetworkMessages(InterfacesScreen);
