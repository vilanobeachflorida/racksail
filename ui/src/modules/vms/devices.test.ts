import { describe, expect, it } from "vitest";
import type { HostReport, MachineSpec, PCIReport } from "./api";
import {
  deviceClass,
  deviceNote,
  groupOf,
  offeredPCI,
  offeredUSB,
  pciName,
  withoutPCI,
  withPCI,
  withUSB,
} from "./devices";

function pci(address: string, fields: Partial<PCIReport> = {}): PCIReport {
  return {
    address,
    vendorId: "10de",
    deviceId: "2684",
    class: "0300",
    iommuGroup: 1,
    passable: true,
    ...fields,
  } as PCIReport;
}

/** A server with a graphics card and its audio behind a bridge, the console's card and a disk controller. */
const host: HostReport = {
  arch: "amd64",
  cpu: { model: "Xeon", cores: 4, threads: 8, virtualization: "vmx" },
  memoryBytes: 8 << 30,
  firmware: { uefi: true } as HostReport["firmware"],
  kvm: true,
  iommu: true,
  hugepages: { total: 0, free: 0, pageBytes: 2 << 20 } as HostReport["hugepages"],
  checks: [],
  groups: [
    { id: 0, devices: [pci("0000:00:02.0", { bootVga: true, passable: false, iommuGroup: 0 })] },
    {
      id: 2,
      devices: [
        pci("0000:00:01.0", { class: "0604", passable: false, iommuGroup: 2 }),
        pci("0000:01:00.0", { iommuGroup: 2, name: "AD102", vendor: "NVIDIA" }),
        pci("0000:01:00.1", { iommuGroup: 2, class: "0403" }),
      ],
    },
    {
      id: 5,
      devices: [pci("0000:02:00.0", { class: "0106", iommuGroup: 5, usedBy: "vm_other" })],
    },
  ],
  usb: [
    {
      path: "1-1",
      bus: 1,
      device: 2,
      vendorId: "10c4",
      productId: "ea60",
      manufacturer: "Silicon Labs",
      product: "Zigbee stick",
    },
    { path: "1-0", bus: 1, device: 1, vendorId: "1d6b", productId: "0002", hub: true },
    {
      path: "1-2",
      bus: 1,
      device: 3,
      vendorId: "0658",
      productId: "0200",
      usedBy: "vm_other",
    },
  ],
} as HostReport;

const vm: MachineSpec = {
  name: "gamer",
  type: "vm",
  source: { type: "empty" },
  cpus: 4,
  memoryMB: 8192,
  disks: [{ name: "root", sizeGB: 64 }],
  state: "running",
};

describe("PCI devices", () => {
  it("go to a virtual machine with their group, but not its bridges", () => {
    expect(groupOf(host, "0000:01:00.0").map((d) => d.address)).toEqual([
      "0000:01:00.0",
      "0000:01:00.1",
    ]);
    const spec = withPCI(vm, host, "0000:01:00.0");
    expect(spec.pci).toEqual([{ address: "0000:01:00.0", gpu: true }, { address: "0000:01:00.1" }]);
    expect(withoutPCI(spec, host, "0000:01:00.1").pci).toEqual([]);
  });

  it("offered to a virtual machine are those it may have and nobody else does", () => {
    expect(offeredPCI(host, vm, "vm_mine").map((d) => d.address)).toEqual([
      "0000:01:00.0",
      "0000:01:00.1",
    ]);
    expect(offeredPCI(host, vm, "vm_other").map((d) => d.address)).toContain("0000:02:00.0");
  });

  it("go to a system container one graphics card at a time, the console's too", () => {
    const box: MachineSpec = { ...vm, type: "container" };
    expect(offeredPCI(host, box).map((d) => d.address)).toEqual(["0000:00:02.0", "0000:01:00.0"]);
    expect(withPCI(box, host, "0000:00:02.0").pci).toEqual([
      { address: "0000:00:02.0", gpu: true },
    ]);
    expect(
      withoutPCI({ ...box, pci: [{ address: "0000:00:02.0" }] }, host, "0000:00:02.0").pci,
    ).toEqual([]);
  });

  it("say what they are and why they can't be passed through", () => {
    expect(deviceClass("0300").id).toBe("vms.class.display");
    expect(deviceClass("0c03").id).toBe("vms.class.usb");
    expect(deviceClass("ff00").id).toBe("vms.class.other");
    const [console] = host.groups?.[0]?.devices ?? [];
    expect(console && deviceNote(console, true)?.message.id).toBe("vms.host.note.console");
    expect(console && deviceNote(console, false)?.message.id).toBe("vms.host.note.iommu");
    // The server's own disks and network cards, and what shares a group
    // with them, stay with it.
    const nvme = pci("0000:05:00.0", {
      class: "0108",
      hostUses: ["disk nvme0n1"],
      passable: false,
    });
    expect(deviceNote(nvme, true)).toEqual({
      message: expect.objectContaining({ id: "vms.host.note.server" }),
      values: { uses: "disk nvme0n1" },
    });
    const sata = pci("0000:05:00.1", { class: "0106", passable: false });
    expect(deviceNote(sata, true, [nvme, sata])).toEqual({
      message: expect.objectContaining({ id: "vms.host.note.group" }),
      values: { device: "0000:05:00.0" },
    });
    expect(deviceNote({ ...sata, passable: true }, true, [sata])?.message.id).toBe(
      "vms.host.note.disks",
    );
    expect(pciName(pci("0000:03:00.0", { vendor: "Intel", name: "I210" }))).toBe("Intel I210");
    expect(pciName(pci("0000:03:00.0"))).toBe("0000:03:00.0");
  });
});

describe("USB devices", () => {
  it("offered are those plugged in that aren't hubs and nobody else has", () => {
    expect(offeredUSB(host, vm).map((u) => u.path)).toEqual(["1-1"]);
    const spec = withUSB(vm, host.usb?.[0] as NonNullable<HostReport["usb"]>[number]);
    expect(spec.usb).toEqual([
      { vendorId: "10c4", productId: "ea60", name: "Silicon Labs Zigbee stick" },
    ]);
    expect(offeredUSB(host, spec)).toEqual([]);
  });
});
