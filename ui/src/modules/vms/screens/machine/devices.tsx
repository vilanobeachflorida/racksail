import { Link } from "@tanstack/react-router";
import { Disc3, Plus, Trash2, Usb } from "lucide-react";
import { useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import type { Kind } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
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
import { asISO, list, type Machine, type MachineSpec, useHost } from "../../api";
import type { Change } from "../../change";
import {
  deviceClass,
  offeredPCI,
  offeredUSB,
  pciDevices,
  pciName,
  sameUSB,
  withoutPCI,
  withPCI,
  withUSB,
} from "../../devices";
import { m } from "../../m";

/** The server's devices passed through to a machine, and the ISO images in its CD drives. */
export function DevicesTab({
  kind,
  isoKind,
  machine,
  change,
}: {
  kind: Kind;
  isoKind: Kind;
  machine: Machine;
  change: Change;
}) {
  const intl = useIntl();
  const allowed = usePermission();
  const own = machine.scope.level === "server";
  // Only the server's own machines get its devices, and only admins see them.
  const host = useHost(own && allowed("vms.host.read"));
  const isos = useResourceList(isoKind);
  const [pick, setPick] = useState({ pci: "", usb: "", iso: "" });
  const s = machine.spec;
  const name = s.name;
  const vm = s.type === "vm";
  const may = allowed(`${kind.name}.update`) && !machine.deletedAt;
  const apply = (spec: MachineSpec, title: string) => change.update({ title }, kind, machine, spec);
  const report = host.data;
  const allPCI = report ? pciDevices(report) : [];
  const pciOffered = report ? offeredPCI(report, s, machine.id) : [];
  const usbMine = list(s.usb);
  const usbOffered = report ? offeredUSB(report, s, machine.id) : [];
  const images = (isos.data?.items ?? [])
    .map(asISO)
    .filter((i) => i.status?.phase === "ready" && !i.deletedAt);
  const isoName = (id: string) => images.find((i) => i.id === id)?.spec.name ?? id;
  const media = list(s.media);
  return (
    <div className="flex flex-col gap-6">
      {vm ? (
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("vms.devices.restartHint"))}
        </p>
      ) : null}
      {!own ? (
        <Alert tone="info">{intl.formatMessage(m("vms.devices.serverOnly"))}</Alert>
      ) : host.isError ? (
        <Alert tone="warning" title={intl.formatMessage(m("vms.devices.hostFailed"))}>
          {intl.formatMessage(m("vms.devices.hostFailedHelp"))}
        </Alert>
      ) : null}
      {own ? (
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("vms.devices.pci"))}</CardTitle>
            <CardDescription>
              {intl.formatMessage(
                vm ? m("vms.devices.pciHelp") : m("vms.devices.pciContainerHelp"),
              )}
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            {list(s.pci).length === 0 ? (
              <p className="text-muted-foreground text-sm">
                {intl.formatMessage(m("vms.devices.noPci"))}
              </p>
            ) : (
              <ul className="flex flex-col divide-y divide-border">
                {list(s.pci).map((p) => {
                  const known = allPCI.find((d) => d.address === p.address);
                  return (
                    <li key={p.address} className="flex items-center justify-between gap-3 py-2">
                      <span className="flex min-w-0 flex-wrap items-center gap-2">
                        <code className="font-mono text-xs">{p.address}</code>
                        {known ? <span className="text-sm">{pciName(known)}</span> : null}
                        {p.gpu ? (
                          <Badge variant="accent">{intl.formatMessage(m("vms.devices.gpu"))}</Badge>
                        ) : null}
                      </span>
                      {may ? (
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          aria-label={intl.formatMessage(m("vms.devices.remove"), {
                            device: p.address,
                          })}
                          onClick={() =>
                            apply(
                              withoutPCI(s, report, p.address),
                              intl.formatMessage(m("vms.devices.removeTitle"), {
                                device: p.address,
                                name,
                              }),
                            )
                          }
                        >
                          <Trash2 aria-hidden="true" />
                        </Button>
                      ) : null}
                    </li>
                  );
                })}
              </ul>
            )}
            {host.isPending && host.fetchStatus !== "idle" ? (
              <Skeleton className="h-10 w-full" />
            ) : report && may ? (
              pciOffered.length > 0 ? (
                <div className="flex flex-wrap items-end gap-2">
                  <Field
                    label={intl.formatMessage(m("vms.devices.addPci"))}
                    className="min-w-64 flex-1"
                  >
                    <Select value={pick.pci} onValueChange={(pci) => setPick({ ...pick, pci })}>
                      <SelectTrigger>
                        <SelectValue placeholder={intl.formatMessage(m("vms.devices.choose"))} />
                      </SelectTrigger>
                      <SelectContent>
                        {pciOffered.map((d) => (
                          <SelectItem key={d.address} value={d.address}>
                            {intl.formatMessage(m("vms.devices.pciOption"), {
                              address: d.address,
                              name: pciName(d),
                              kind: intl.formatMessage(deviceClass(d.class)),
                            })}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </Field>
                  <Button
                    variant="outline"
                    disabled={pick.pci === ""}
                    onClick={() =>
                      apply(
                        withPCI(s, report, pick.pci),
                        intl.formatMessage(m("vms.devices.addTitle"), { device: pick.pci, name }),
                      )
                    }
                  >
                    <Plus aria-hidden="true" />
                    {intl.formatMessage(m("vms.devices.add"))}
                  </Button>
                </div>
              ) : (
                <p className="text-muted-foreground text-sm">
                  {intl.formatMessage(m("vms.devices.noPciFree"), {
                    link: (
                      <Link
                        to="/vms/host"
                        className="text-primary underline-offset-4 hover:underline focus-visible:focus-ring"
                      >
                        {intl.formatMessage(m("vms.nav.host"))}
                      </Link>
                    ),
                  })}
                </p>
              )
            ) : null}
          </CardContent>
        </Card>
      ) : null}
      {own ? (
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("vms.devices.usb"))}</CardTitle>
            <CardDescription>{intl.formatMessage(m("vms.devices.usbHelp"))}</CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            {usbMine.length === 0 ? (
              <p className="text-muted-foreground text-sm">
                {intl.formatMessage(m("vms.devices.noUsb"))}
              </p>
            ) : (
              <ul className="flex flex-col divide-y divide-border">
                {usbMine.map((u) => {
                  const id = `${u.vendorId}:${u.productId}`;
                  return (
                    <li
                      key={`${id}-${u.serial ?? ""}`}
                      className="flex items-center justify-between gap-3 py-2"
                    >
                      <span className="flex min-w-0 flex-wrap items-center gap-2">
                        <Usb className="size-4 text-muted-foreground" aria-hidden="true" />
                        <code className="font-mono text-xs">{id}</code>
                        {u.name ? <span className="text-sm">{u.name}</span> : null}
                      </span>
                      {may ? (
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          aria-label={intl.formatMessage(m("vms.devices.remove"), { device: id })}
                          onClick={() =>
                            apply(
                              { ...s, usb: usbMine.filter((x) => !sameUSB(x, u)) },
                              intl.formatMessage(m("vms.devices.removeTitle"), {
                                device: id,
                                name,
                              }),
                            )
                          }
                        >
                          <Trash2 aria-hidden="true" />
                        </Button>
                      ) : null}
                    </li>
                  );
                })}
              </ul>
            )}
            {report && may && usbOffered.length > 0 ? (
              <div className="flex flex-wrap items-end gap-2">
                <Field
                  label={intl.formatMessage(m("vms.devices.addUsb"))}
                  className="min-w-64 flex-1"
                >
                  <Select value={pick.usb} onValueChange={(usb) => setPick({ ...pick, usb })}>
                    <SelectTrigger>
                      <SelectValue placeholder={intl.formatMessage(m("vms.devices.choose"))} />
                    </SelectTrigger>
                    <SelectContent>
                      {usbOffered.map((u) => (
                        <SelectItem key={u.path} value={u.path}>
                          {intl.formatMessage(m("vms.devices.usbOption"), {
                            id: `${u.vendorId}:${u.productId}`,
                            name: [u.manufacturer, u.product].filter(Boolean).join(" "),
                          })}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </Field>
                <Button
                  variant="outline"
                  disabled={pick.usb === ""}
                  onClick={() => {
                    const u = usbOffered.find((x) => x.path === pick.usb);
                    if (u) {
                      apply(
                        withUSB(s, u),
                        intl.formatMessage(m("vms.devices.addTitle"), {
                          device: `${u.vendorId}:${u.productId}`,
                          name,
                        }),
                      );
                    }
                  }}
                >
                  <Plus aria-hidden="true" />
                  {intl.formatMessage(m("vms.devices.add"))}
                </Button>
              </div>
            ) : null}
          </CardContent>
        </Card>
      ) : null}
      {vm ? (
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("vms.devices.media"))}</CardTitle>
            <CardDescription>{intl.formatMessage(m("vms.devices.mediaHelp"))}</CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            {media.length === 0 ? (
              <p className="text-muted-foreground text-sm">
                {intl.formatMessage(m("vms.devices.noMedia"))}
              </p>
            ) : (
              <ul className="flex flex-col divide-y divide-border">
                {media.map((md, i) => (
                  <li key={md.iso} className="flex items-center justify-between gap-3 py-2">
                    <span className="flex min-w-0 flex-wrap items-center gap-2">
                      <Disc3 className="size-4 text-muted-foreground" aria-hidden="true" />
                      <span className="text-sm">{isoName(md.iso)}</span>
                      {md.boot ? (
                        <Badge variant="info">{intl.formatMessage(m("vms.devices.boots"))}</Badge>
                      ) : null}
                    </span>
                    {may ? (
                      <span className="flex gap-1">
                        <Button
                          variant="ghost"
                          size="sm"
                          onClick={() =>
                            apply(
                              {
                                ...s,
                                media: media.map((x, j) => ({
                                  ...x,
                                  boot: j === i ? !x.boot : false,
                                })),
                              },
                              intl.formatMessage(
                                md.boot ? m("vms.devices.noBootTitle") : m("vms.devices.bootTitle"),
                                { iso: isoName(md.iso), name },
                              ),
                            )
                          }
                        >
                          {intl.formatMessage(
                            md.boot ? m("vms.devices.noBoot") : m("vms.devices.boot"),
                          )}
                        </Button>
                        <Button
                          variant="ghost"
                          size="icon-sm"
                          aria-label={intl.formatMessage(m("vms.devices.eject"), {
                            iso: isoName(md.iso),
                          })}
                          onClick={() =>
                            apply(
                              { ...s, media: media.filter((_, j) => j !== i) },
                              intl.formatMessage(m("vms.devices.ejectTitle"), {
                                iso: isoName(md.iso),
                                name,
                              }),
                            )
                          }
                        >
                          <Trash2 aria-hidden="true" />
                        </Button>
                      </span>
                    ) : null}
                  </li>
                ))}
              </ul>
            )}
            {may && media.length < 4 ? (
              images.some((i) => !media.some((md) => md.iso === i.id)) ? (
                <div className="flex flex-wrap items-end gap-2">
                  <Field
                    label={intl.formatMessage(m("vms.devices.insert"))}
                    className="min-w-64 flex-1"
                  >
                    <Select value={pick.iso} onValueChange={(iso) => setPick({ ...pick, iso })}>
                      <SelectTrigger>
                        <SelectValue placeholder={intl.formatMessage(m("vms.devices.choose"))} />
                      </SelectTrigger>
                      <SelectContent>
                        {images
                          .filter((i) => !media.some((md) => md.iso === i.id))
                          .map((i) => (
                            <SelectItem key={i.id} value={i.id}>
                              {i.spec.name}
                            </SelectItem>
                          ))}
                      </SelectContent>
                    </Select>
                  </Field>
                  <Button
                    variant="outline"
                    disabled={pick.iso === ""}
                    onClick={() =>
                      apply(
                        { ...s, media: [...media, { iso: pick.iso }] },
                        intl.formatMessage(m("vms.devices.insertTitle"), {
                          iso: isoName(pick.iso),
                          name,
                        }),
                      )
                    }
                  >
                    <Plus aria-hidden="true" />
                    {intl.formatMessage(m("vms.devices.insertButton"))}
                  </Button>
                </div>
              ) : (
                <p className="text-muted-foreground text-sm">
                  {intl.formatMessage(m("vms.devices.noImages"), {
                    link: (
                      <Link
                        to="/vms/isos"
                        className="text-primary underline-offset-4 hover:underline focus-visible:focus-ring"
                      >
                        {intl.formatMessage(m("vms.nav.isos"))}
                      </Link>
                    ),
                  })}
                </p>
              )
            ) : null}
          </CardContent>
        </Card>
      ) : null}
    </div>
  );
}
