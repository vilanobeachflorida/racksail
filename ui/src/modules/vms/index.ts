import { Copy, Cpu, Disc3, Import, MonitorCog, Plus, SquareTerminal } from "lucide-react";
import { defineModule } from "../types";
import { m } from "./m";

export default defineModule({
  id: "vms",
  name: m("vms.name"),
  description: m("vms.description"),
  icon: MonitorCog,
  nav: [
    {
      id: "machines",
      label: m("vms.nav.machines"),
      icon: MonitorCog,
      to: "/",
      permission: "vms.machine.read",
    },
  ],
  routes: [
    { path: "/", title: m("vms.machines.title"), screen: () => import("./screens/machines") },
    {
      path: "/machines",
      title: m("vms.machines.title"),
      screen: () => import("./screens/machines"),
    },
    { path: "/machines/new", title: m("vms.wizard.title"), screen: () => import("./screens/new") },
    {
      path: "/machines/$id",
      title: m("vms.machine.title"),
      screen: () => import("./screens/machine"),
    },
    {
      path: "/machines/$id/edit",
      title: m("vms.settings.title"),
      screen: () => import("./screens/edit"),
    },
    { path: "/isos", title: m("vms.isos.title"), screen: () => import("./screens/isos") },
    {
      path: "/isos/new",
      title: m("vms.isos.addHeading"),
      screen: () => import("./screens/isos-new"),
    },
    { path: "/host", title: m("vms.host.title"), screen: () => import("./screens/host") },
  ],
  homeCards: [
    {
      id: "machines",
      title: m("vms.cards.machines"),
      card: () => import("./cards/machines"),
      size: "small",
      permission: "vms.machine.read",
    },
  ],
  commands: [
    {
      id: "new-machine",
      label: m("vms.commands.newMachine"),
      icon: Plus,
      keywords: ["vm", "virtual machine", "system container", "incus", "windows", "linux"],
      permission: "vms.machine.create",
      run: ({ navigate }) => navigate("/vms/machines/new"),
    },
    {
      id: "import-machine",
      label: m("vms.commands.importMachine"),
      icon: Import,
      keywords: ["unraid", "libvirt", "xml", "migrate", "qcow2", "vmdk"],
      permission: "vms.machine.create",
      run: ({ navigate }) => navigate("/vms/machines/new?from=import"),
    },
    {
      id: "add-iso",
      label: m("vms.commands.addISO"),
      icon: Disc3,
      keywords: ["iso", "installer", "image", "upload", "download", "virtio"],
      permission: "vms.iso.create",
      run: ({ navigate }) => navigate("/vms/isos/new"),
    },
    {
      id: "hardware",
      label: m("vms.commands.hardware"),
      icon: Cpu,
      keywords: ["iommu", "passthrough", "gpu", "pci", "usb", "kvm", "hugepages"],
      permission: "vms.host.read",
      run: ({ navigate }) => navigate("/vms/host"),
    },
  ],
  resourceCommands: [
    {
      id: "console",
      kinds: ["vms.machine"],
      label: m("vms.commands.console"),
      icon: SquareTerminal,
      keywords: ["screen", "serial", "spice", "vnc", "terminal"],
      permission: "vms.machine.console",
      run: ({ navigate, resource }) =>
        navigate(`/vms/machines/${encodeURIComponent(resource.id)}?tab=console`),
    },
    {
      id: "clone",
      kinds: ["vms.machine"],
      label: m("vms.commands.clone"),
      icon: Copy,
      keywords: ["copy", "duplicate"],
      permission: "vms.machine.create",
      run: ({ navigate, resource }) =>
        navigate(`/vms/machines/new?clone=${encodeURIComponent(resource.id)}`),
    },
  ],
  tabs: [
    {
      id: "pool-machines",
      kinds: ["storage.pool"],
      title: m("vms.tabs.poolMachines"),
      tab: () => import("./tabs/pool"),
      permission: "vms.machine.read",
    },
  ],
  assistantHints: [
    {
      id: "vms",
      description: m("vms.hints.module"),
      examples: [m("vms.hints.moduleNew"), m("vms.hints.moduleWindows")],
    },
    {
      id: "machine",
      kind: "vms.machine",
      description: m("vms.hints.machine"),
      examples: [m("vms.hints.machineWhy"), m("vms.hints.machineBigger")],
    },
    {
      id: "snapshot",
      kind: "vms.machine",
      action: "snapshot",
      description: m("vms.hints.snapshot"),
      examples: [m("vms.hints.snapshotBefore")],
    },
    {
      id: "migrate",
      kind: "vms.machine",
      action: "migrate",
      description: m("vms.hints.migrate"),
      examples: [m("vms.hints.migrateLive")],
    },
    {
      id: "iso",
      kind: "vms.iso",
      description: m("vms.hints.iso"),
      examples: [m("vms.hints.isoDebian"), m("vms.hints.isoDrivers")],
    },
  ],
});
