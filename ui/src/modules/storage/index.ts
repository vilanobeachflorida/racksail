import { Database, Download, FolderOpen, Gauge, HardDrive, Plus, Zap } from "lucide-react";
import { defineModule } from "../types";
import { m } from "./ids";

type Routes = typeof import("./routes");

const lazy = () => import("./lazy");

const screen = (name: keyof Routes) => () =>
  lazy()
    .then((l) => l.routes())
    .then((routes) => ({ default: routes[name] }));

const go =
  (to: string) =>
  ({ navigate }: { navigate: (to: string) => void }) =>
    navigate(to);

export default defineModule({
  id: "storage",
  name: m("storage.name"),
  description: m("storage.description"),
  icon: HardDrive,
  nav: [
    // The rail keeps an entry lit while any screen below it shows, so the
    // first one is named for the whole module.
    { id: "overview", label: m("storage.name"), icon: Gauge, to: "/", order: 1 },
    {
      id: "disks",
      label: m("storage.nav.disks"),
      icon: HardDrive,
      to: "/disks",
      order: 2,
      permission: "storage.disk.read",
    },
    {
      id: "pools",
      label: m("storage.nav.pools"),
      icon: Database,
      to: "/pools",
      order: 3,
      permission: "storage.pool.read",
    },
    {
      id: "cache",
      label: m("storage.nav.cache"),
      icon: Zap,
      to: "/cache",
      order: 4,
      permission: "storage.pool.read",
    },
    {
      id: "volumes",
      label: m("storage.nav.volumes"),
      icon: FolderOpen,
      to: "/volumes",
      order: 5,
      permission: "storage.volume.read",
    },
  ],
  // Titles are the rail's and the kinds' words, which the shell has already.
  routes: [
    { path: "/", title: m("storage.name"), screen: screen("Overview") },
    { path: "/disks", title: m("storage.nav.disks"), screen: screen("Disks") },
    { path: "/disks/$diskId", title: m("storage.kinds.disk.title"), screen: screen("Disk") },
    { path: "/pools", title: m("storage.nav.pools"), screen: screen("Pools") },
    { path: "/pools/new", title: m("storage.command.newPool"), screen: screen("NewPool") },
    { path: "/pools/$poolId", title: m("storage.kinds.pool.title"), screen: screen("Pool") },
    { path: "/import", title: m("storage.command.import"), screen: screen("Import") },
    { path: "/cache", title: m("storage.nav.cache"), screen: screen("Cache") },
    { path: "/volumes", title: m("storage.nav.volumes"), screen: screen("Volumes") },
    {
      path: "/volumes/$volumeId",
      title: m("storage.kinds.volume.title"),
      screen: screen("Volume"),
    },
  ],
  homeCards: [
    {
      id: "health",
      title: m("storage.name"),
      card: () => lazy().then((l) => l.card()),
      size: "medium",
      order: 20,
      permission: "storage.pool.read",
    },
  ],
  settings: [
    {
      id: "disks",
      title: m("storage.name"),
      description: m("storage.settings.description"),
      page: screen("Settings"),
      permission: "storage.settings.read",
    },
  ],
  commands: [
    {
      id: "disks",
      label: m("storage.command.disks"),
      icon: HardDrive,
      keywords: ["smart", "health", "temperature", "burn-in", "hdd", "ssd"],
      permission: "storage.disk.read",
      run: go("/storage/disks"),
    },
    {
      id: "new-pool",
      label: m("storage.command.newPool"),
      icon: Plus,
      keywords: ["raid", "btrfs", "zfs", "mdadm", "snapraid", "array"],
      permission: "storage.pool.create",
      run: go("/storage/pools/new"),
    },
    {
      id: "import",
      label: m("storage.command.import"),
      icon: Download,
      keywords: ["unraid", "migrate", "existing", "array"],
      permission: "storage.pool.create",
      run: go("/storage/import"),
    },
  ],
  assistantHints: [
    {
      id: "health",
      description: m("storage.hint.health"),
      examples: [m("storage.hint.health.example1"), m("storage.hint.health.example2")],
      permission: "storage.disk.read",
    },
    {
      id: "replace",
      kind: "storage.pool",
      action: "replace_disk",
      description: m("storage.hint.replace"),
      examples: [m("storage.hint.replace.example1")],
      permission: "storage.pool.update",
    },
    {
      id: "new-pool",
      kind: "storage.pool",
      description: m("storage.hint.newPool"),
      examples: [m("storage.hint.newPool.example1"), m("storage.hint.newPool.example2")],
      permission: "storage.pool.create",
    },
    {
      id: "burn-in",
      kind: "storage.disk",
      action: "burn_in",
      description: m("storage.hint.burnIn"),
      examples: [m("storage.hint.burnIn.example1")],
      permission: "storage.disk.update",
    },
  ],
  tabs: [
    {
      id: "volumes",
      kinds: ["shares.share", "containers.app", "vms.machine"],
      title: m("storage.name"),
      tab: () => lazy().then((l) => l.ownerTab()),
      order: 50,
      permission: "storage.volume.read",
    },
  ],
});
