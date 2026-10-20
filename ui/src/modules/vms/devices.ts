import type { MessageDescriptor } from "react-intl";
import { type HostReport, list, type MachineSpec, type PCIReport, type USBReport } from "./api";
import { m } from "./m";

/*
 * What the screens work out from the server's hardware: which PCI devices
 * go to a machine together, which a machine may still be given, and how
 * to say what a device is and why it can't be passed through. The panel
 * checks all of it again when the machine is planned.
 */

/** Whether a PCI device is a bridge, which a group holds beside what hangs from it. */
export function isBridge(d: Pick<PCIReport, "class">): boolean {
  return d.class === "0604" || d.class === "0600";
}

/** Whether a PCI device is a graphics card. */
export function isGPU(d: Pick<PCIReport, "class">): boolean {
  return d.class.startsWith("03");
}

/** Every PCI device of the server, whatever its group. */
export function pciDevices(host: HostReport): PCIReport[] {
  return list(host.groups).flatMap((g) => list(g.devices));
}

/** The devices of a group that go to a virtual machine with one of them: all but its bridges. */
export function groupOf(host: HostReport, address: string): PCIReport[] {
  const group = list(host.groups).find((g) => list(g.devices).some((d) => d.address === address));
  return list(group?.devices).filter((d) => d.address === address || !isBridge(d));
}

/**
 * The PCI devices a machine may still be given: for a virtual machine those
 * that can be passed through and no other machine has, and for a system
 * container any graphics card, which containers share.
 */
export function offeredPCI(host: HostReport, spec: MachineSpec, id?: string): PCIReport[] {
  const mine = new Set(list(spec.pci).map((p) => p.address));
  const container = spec.type === "container";
  return pciDevices(host)
    .filter((d) => !mine.has(d.address))
    .filter((d) =>
      container ? isGPU(d) : d.passable && (!d.usedBy || d.usedBy === id) && !isBridge(d),
    );
}

/** A machine's settings with a PCI device, and for a virtual machine the rest of its group. */
export function withPCI(spec: MachineSpec, host: HostReport, address: string): MachineSpec {
  const devices =
    spec.type === "container"
      ? pciDevices(host).filter((d) => d.address === address)
      : groupOf(host, address);
  const pci = list(spec.pci);
  for (const d of devices) {
    if (!pci.some((p) => p.address === d.address)) {
      pci.push({ address: d.address, ...(isGPU(d) ? { gpu: true } : {}) });
    }
  }
  return { ...spec, pci };
}

/** A machine's settings without a PCI device, and for a virtual machine the rest of its group. */
export function withoutPCI(
  spec: MachineSpec,
  host: HostReport | undefined,
  address: string,
): MachineSpec {
  const gone = new Set(
    spec.type === "vm" && host ? groupOf(host, address).map((d) => d.address) : [address],
  );
  gone.add(address);
  return { ...spec, pci: list(spec.pci).filter((p) => !gone.has(p.address)) };
}

/** Whether a USB device of the server is one a machine already has. */
export function sameUSB(
  a: { vendorId: string; productId: string; serial?: string },
  b: { vendorId: string; productId: string; serial?: string },
): boolean {
  return (
    a.vendorId === b.vendorId &&
    a.productId === b.productId &&
    (a.serial ?? "") === (b.serial ?? "")
  );
}

/** The USB devices a machine may still be given: those plugged in that aren't hubs and nobody has. */
export function offeredUSB(host: HostReport, spec: MachineSpec, id?: string): USBReport[] {
  const mine = list(spec.usb);
  return list(host.usb).filter(
    (u) => !u.hub && !mine.some((x) => sameUSB(x, u)) && (!u.usedBy || u.usedBy === id),
  );
}

/** A machine's settings with a USB device, as people know it. */
export function withUSB(spec: MachineSpec, u: USBReport): MachineSpec {
  const name = [u.manufacturer, u.product].filter(Boolean).join(" ").slice(0, 128);
  return {
    ...spec,
    usb: [
      ...list(spec.usb),
      {
        vendorId: u.vendorId,
        productId: u.productId,
        ...(u.serial ? { serial: u.serial } : {}),
        ...(name ? { name } : {}),
      },
    ],
  };
}

/** What kind of device a PCI class code is, in words. */
export function deviceClass(code: string): MessageDescriptor {
  const c = code.toLowerCase();
  if (c.startsWith("03")) return m("vms.class.display");
  if (c.startsWith("04")) return m("vms.class.audio");
  if (c.startsWith("02")) return m("vms.class.network");
  if (c.startsWith("01")) return m("vms.class.storage");
  if (c === "0c03") return m("vms.class.usb");
  if (c.startsWith("06")) return m("vms.class.bridge");
  return m("vms.class.other");
}

/** A note on a PCI device, with what it names. */
export type DeviceNote = { message: MessageDescriptor; values?: Record<string, string> };

/** Why the server keeps a PCI device for itself, as the panel decides it. */
function keptBy(d: PCIReport, iommu: boolean): DeviceNote | undefined {
  const c = d.class.toLowerCase();
  if (!iommu || d.iommuGroup < 0) return { message: m("vms.host.note.iommu") };
  if (isBridge(d)) return { message: m("vms.host.note.bridge") };
  if (d.bootVga) return { message: m("vms.host.note.console") };
  if (c.startsWith("06") || c === "0500" || c === "0c05" || c === "0800") {
    return { message: m("vms.host.note.board") };
  }
  const uses = list(d.hostUses);
  if (uses.length > 0)
    return { message: m("vms.host.note.server"), values: { uses: uses.join(", ") } };
  return undefined;
}

/**
 * Why a PCI device can't be passed through, or what to be careful of, as
 * the panel decides it: a device goes with its whole group, so one the
 * server keeps holds back the rest of its group.
 */
export function deviceNote(
  d: PCIReport,
  iommu: boolean,
  group: readonly PCIReport[] = [],
): DeviceNote | undefined {
  const kept = keptBy(d, iommu);
  if (kept) return kept;
  if (!d.passable) {
    const stuck = group.find((o) => o.address !== d.address && !isBridge(o) && keptBy(o, iommu));
    if (stuck) return { message: m("vms.host.note.group"), values: { device: stuck.address } };
  }
  const c = d.class.toLowerCase();
  if (c.startsWith("01")) return { message: m("vms.host.note.disks") };
  if (c.startsWith("02")) return { message: m("vms.host.note.network") };
  if (c === "0c03") return { message: m("vms.host.note.usb") };
  return undefined;
}

/** What a PCI device is called: its vendor and name, or its address. */
export function pciName(d: Pick<PCIReport, "vendor" | "name" | "address">): string {
  return [d.vendor, d.name].filter(Boolean).join(" ") || d.address;
}
