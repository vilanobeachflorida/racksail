import { Link } from "@tanstack/react-router";
import { CircleCheck, CircleX, Cpu, Lock, MemoryStick, TriangleAlert, Usb } from "lucide-react";
import { useId, useState } from "react";
import type { MessageDescriptor } from "react-intl";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Switch } from "@/design/components/ui/choice";
import { Badge } from "@/design/components/ui/display";
import { Label } from "@/design/components/ui/field";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState, StatTile } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useFormat } from "@/lib/format";
import { type HostReport, list, machinePath, useHost } from "../api";
import { deviceClass, deviceNote, isBridge } from "../devices";
import { m } from "../m";
import { VmsScreen } from "../shared";

const checkIcons = { ok: CircleCheck, warning: TriangleAlert, error: CircleX };
const checkTones = { ok: "text-success", warning: "text-warning", error: "text-danger" };

/** The words of each hardware check the panel makes, by what it checks and how it went. */
const checkWords: Record<string, MessageDescriptor> = {
  "virtualization.ok": m("vms.check.virtualization.ok"),
  "virtualization.error": m("vms.check.virtualization.error"),
  "kvm.ok": m("vms.check.kvm.ok"),
  "kvm.error": m("vms.check.kvm.error"),
  "iommu.ok": m("vms.check.iommu.ok"),
  "iommu.warning": m("vms.check.iommu.warning"),
  "nested.warning": m("vms.check.nested.warning"),
  "hugepages.ok": m("vms.check.hugepages.ok"),
};

function Checks({ host }: { host: HostReport }) {
  const intl = useIntl();
  const f = useFormat();
  const pages = (count: number) =>
    f.bytes(count * (host.hugepages.pageBytes ?? 0), { binary: true });
  return (
    <ul className="flex flex-col gap-3">
      {list(host.checks).map((c) => {
        const Icon = checkIcons[c.status] ?? CircleCheck;
        const words = checkWords[`${c.id}.${c.status}`];
        const text = words
          ? intl.formatMessage(words, {
              kind: (host.cpu.virtualization ?? "").toUpperCase(),
              hypervisor: host.nested ?? "",
              total: pages(host.hugepages.total ?? 0),
              free: pages(host.hugepages.free ?? 0),
            })
          : c.message;
        return (
          <li key={c.id} className="flex items-start gap-3">
            <Icon
              className={`mt-0.5 size-4 shrink-0 ${checkTones[c.status] ?? ""}`}
              aria-hidden="true"
            />
            <span className="text-sm">{text}</span>
          </li>
        );
      })}
    </ul>
  );
}

function Groups({ host, passableOnly }: { host: HostReport; passableOnly: boolean }) {
  const intl = useIntl();
  const groups = list(host.groups)
    .map((g) => ({ ...g, devices: list(g.devices) }))
    .filter((g) => !passableOnly || g.devices.some((d) => d.passable));
  if (groups.length === 0) {
    return (
      <EmptyState
        title={intl.formatMessage(m("vms.host.noDevices"))}
        description={intl.formatMessage(m("vms.host.noDevicesHelp"))}
      />
    );
  }
  return (
    <Table>
      <TableCaption className="sr-only">{intl.formatMessage(m("vms.host.groups"))}</TableCaption>
      <TableHeader>
        <TableRow>
          <TableHead>{intl.formatMessage(m("vms.host.group"))}</TableHead>
          <TableHead>{intl.formatMessage(m("vms.host.address"))}</TableHead>
          <TableHead>{intl.formatMessage(m("vms.host.device"))}</TableHead>
          <TableHead>{intl.formatMessage(m("vms.host.kind"))}</TableHead>
          <TableHead>{intl.formatMessage(m("vms.host.driver"))}</TableHead>
          <TableHead>{intl.formatMessage(m("vms.host.passthrough"))}</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {groups.map((g) =>
          g.devices.map((d, i) => {
            const note = deviceNote(d, host.iommu, g.devices);
            const together = list(d.together);
            return (
              <TableRow
                key={d.address}
                className={i === 0 ? "border-t-2 border-t-border-strong" : undefined}
              >
                <TableCell className="tabular-nums">
                  {i === 0
                    ? g.id < 0
                      ? intl.formatMessage(m("vms.host.noGroup"))
                      : intl.formatNumber(g.id)
                    : null}
                </TableCell>
                <TableCell>
                  <code className="font-mono text-xs">{d.address}</code>
                </TableCell>
                <TableCell>
                  <div className="flex min-w-0 flex-col">
                    <span>{d.name || d.deviceId}</span>
                    <span className="text-muted-foreground text-xs">{d.vendor || d.vendorId}</span>
                  </div>
                </TableCell>
                <TableCell>{intl.formatMessage(deviceClass(d.class))}</TableCell>
                <TableCell>
                  {d.driver ? <code className="font-mono text-xs">{d.driver}</code> : null}
                </TableCell>
                <TableCell>
                  <div className="flex flex-col gap-1">
                    {d.usedBy ? (
                      <Link
                        to={machinePath(d.usedBy)}
                        className="text-primary text-sm underline-offset-4 hover:underline focus-visible:focus-ring"
                      >
                        {intl.formatMessage(m("vms.host.usedBy"))}
                      </Link>
                    ) : isBridge(d) ? null : d.passable ? (
                      <Badge variant="success">{intl.formatMessage(m("vms.host.passable"))}</Badge>
                    ) : (
                      <Badge variant="neutral">
                        {intl.formatMessage(m("vms.host.notPassable"))}
                      </Badge>
                    )}
                    {note ? (
                      <span className="text-muted-foreground text-xs">
                        {intl.formatMessage(note.message, note.values)}
                      </span>
                    ) : null}
                    {together.length > 0 && !isBridge(d) ? (
                      <span className="text-muted-foreground text-xs">
                        {intl.formatMessage(m("vms.host.together"), {
                          devices: together.join(", "),
                        })}
                      </span>
                    ) : null}
                  </div>
                </TableCell>
              </TableRow>
            );
          }),
        )}
      </TableBody>
    </Table>
  );
}

function Host() {
  const intl = useIntl();
  const f = useFormat();
  const allowed = usePermission();
  const switchId = useId();
  const may = allowed("vms.host.read");
  const host = useHost(may);
  const [passableOnly, setPassableOnly] = useState(false);
  if (!may) {
    return (
      <EmptyState
        icon={Lock}
        title={intl.formatMessage(m("vms.host.denied"))}
        description={intl.formatMessage(m("vms.host.deniedHelp"))}
      />
    );
  }
  if (host.isPending) {
    return <Skeleton className="h-96 w-full" />;
  }
  if (host.isError || !host.data) {
    return (
      <ErrorState
        title={intl.formatMessage(m("vms.host.failed"))}
        error={host.error}
        headingLevel={1}
        onRetry={() => void host.refetch()}
      />
    );
  }
  const h = host.data;
  const usb = list(h.usb).filter((u) => !u.hub);
  return (
    <div className="mx-auto flex max-w-6xl flex-col gap-6">
      <header className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{intl.formatMessage(m("vms.host.title"))}</h1>
        <p className="max-w-prose text-muted-foreground">
          {intl.formatMessage(m("vms.host.description"))}
        </p>
      </header>
      <div className="grid gap-3 sm:grid-cols-3">
        <StatTile
          icon={Cpu}
          label={intl.formatMessage(m("vms.host.cpu"))}
          value={h.cpu.model || h.arch}
          chart={
            <p className="text-muted-foreground text-xs">
              {intl.formatMessage(m("vms.host.threads"), {
                threads: h.cpu.threads,
                cores: h.cpu.cores,
              })}
            </p>
          }
        />
        <StatTile
          icon={MemoryStick}
          label={intl.formatMessage(m("vms.host.memory"))}
          value={f.bytes(h.memoryBytes, { binary: true })}
        />
        <StatTile
          icon={Usb}
          label={intl.formatMessage(m("vms.host.usbCount"))}
          value={f.number(usb.length)}
        />
      </div>
      <Card>
        <CardHeader>
          <CardTitle>{intl.formatMessage(m("vms.host.checks"))}</CardTitle>
          {h.incus ? (
            <CardDescription>
              {intl.formatMessage(m("vms.host.incus"), { version: h.incus })}
            </CardDescription>
          ) : (
            <CardDescription>{intl.formatMessage(m("vms.host.noIncus"))}</CardDescription>
          )}
        </CardHeader>
        <CardContent>
          <Checks host={h} />
        </CardContent>
      </Card>
      <section className="flex flex-col gap-3" aria-labelledby="vms-groups">
        <div className="flex flex-wrap items-end justify-between gap-3">
          <div className="flex flex-col gap-1">
            <h2 id="vms-groups" className="font-semibold text-lg">
              {intl.formatMessage(m("vms.host.groups"))}
            </h2>
            <p className="max-w-prose text-muted-foreground text-sm">
              {intl.formatMessage(m("vms.host.groupsHelp"))}
            </p>
          </div>
          <div className="flex items-center gap-2">
            <Switch id={switchId} checked={passableOnly} onCheckedChange={setPassableOnly} />
            <Label htmlFor={switchId}>{intl.formatMessage(m("vms.host.passableOnly"))}</Label>
          </div>
        </div>
        <Groups host={h} passableOnly={passableOnly} />
      </section>
      <Card>
        <CardHeader>
          <CardTitle>{intl.formatMessage(m("vms.host.usb"))}</CardTitle>
          <CardDescription>{intl.formatMessage(m("vms.host.usbHelp"))}</CardDescription>
        </CardHeader>
        <CardContent>
          {usb.length === 0 ? (
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("vms.host.noUsb"))}
            </p>
          ) : (
            <ul className="flex flex-col divide-y divide-border">
              {usb.map((u) => (
                <li key={u.path} className="flex flex-wrap items-center justify-between gap-2 py-2">
                  <span className="flex flex-wrap items-center gap-2">
                    <code className="font-mono text-xs">{`${u.vendorId}:${u.productId}`}</code>
                    <span className="text-sm">
                      {[u.manufacturer, u.product].filter(Boolean).join(" ")}
                    </span>
                  </span>
                  {u.usedBy ? (
                    <Link
                      to={machinePath(u.usedBy)}
                      className="text-primary text-sm underline-offset-4 hover:underline focus-visible:focus-ring"
                    >
                      {intl.formatMessage(m("vms.host.usedBy"))}
                    </Link>
                  ) : null}
                </li>
              ))}
            </ul>
          )}
        </CardContent>
      </Card>
    </div>
  );
}

/** /vms/host: what the server can do for machines, its devices by IOMMU group and its USB devices. */
export default function HostScreen() {
  return <VmsScreen>{() => <Host />}</VmsScreen>;
}
