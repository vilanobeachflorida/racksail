import {
  Database,
  Download,
  FolderOpen,
  Gauge,
  HardDrive,
  ListChecks,
  Plus,
  ScanSearch,
  Zap,
} from "lucide-react";
import { defineModule } from "../types";
import { m } from "./ids";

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
    { id: "overview", label: m("storage.nav.overview"), icon: Gauge, to: "/", order: 1 },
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
  routes: [
    { path: "/", title: m("storage.overview.title"), screen: () => import("./overview") },
    { path: "/disks", title: m("storage.disks.title"), screen: () => import("./disks") },
    { path: "/disks/$diskId", title: m("storage.disk.route"), screen: () => import("./disk") },
    { path: "/pools", title: m("storage.pools.title"), screen: () => import("./pools") },
    { path: "/pools/new", title: m("storage.newPool.title"), screen: () => import("./new-pool") },
    { path: "/pools/$poolId", title: m("storage.pool.route"), screen: () => import("./pool") },
    { path: "/import", title: m("storage.import.title"), screen: () => import("./import") },
    { path: "/cache", title: m("storage.cache.title"), screen: () => import("./cache") },
    { path: "/volumes", title: m("storage.volumes.title"), screen: () => import("./volumes") },
    {
      path: "/volumes/$volumeId",
      title: m("storage.volume.route"),
      screen: () => import("./volume"),
    },
  ],
  homeCards: [
    {
      id: "health",
      title: m("storage.card.title"),
      card: () => import("./card"),
      size: "medium",
      order: 20,
      permission: "storage.pool.read",
    },
  ],
  settings: [
    {
      id: "disks",
      title: m("storage.settings.title"),
      description: m("storage.settings.description"),
      page: () => import("./settings"),
      permission: "storage.settings.read",
    },
  ],
  commands: [
    {
      id: "open",
      label: m("storage.command.open"),
      icon: Gauge,
      keywords: ["disks", "pools", "raid", "smart", "health"],
      run: go("/storage"),
    },
    {
      id: "disks",
      label: m("storage.command.disks"),
      icon: HardDrive,
      keywords: ["smart", "temperature", "burn-in", "hdd", "ssd"],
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
  tabs: [
    {
      id: "volumes",
      kinds: ["shares.share", "containers.app", "vms.machine"],
      title: m("storage.tab.title"),
      tab: () => import("./owner-tab"),
      order: 50,
      permission: "storage.volume.read",
    },
  ],
  inbox: [
    {
      codes: ["disk_failing", "disk_warning", "disk_missing"],
      actions: (item) =>
        item.subject
          ? [
              {
                id: "open-disk",
                label: m("storage.inbox.openDisk"),
                icon: HardDrive,
                run: go(`/storage/disks/${item.subject}`),
              },
            ]
          : [],
    },
    {
      codes: ["pool_degraded", "pool_failing", "pool_full", "pool_filling", "pool_read_only"],
      actions: (item) =>
        item.subject
          ? [
              {
                id: "open-pool",
                label: m("storage.inbox.openPool"),
                icon: Database,
                run: go(`/storage/pools/${item.subject}`),
              },
            ]
          : [],
    },
  ],
  resourceCommands: [
    {
      id: "disk-health",
      kinds: ["storage.disk"],
      label: m("storage.command.diskHealth"),
      icon: ListChecks,
      permission: "storage.disk.read",
      run: ({ navigate, resource }) => navigate(`/storage/disks/${resource.id}`),
    },
    {
      id: "pool-open",
      kinds: ["storage.pool"],
      label: m("storage.command.poolOpen"),
      icon: ScanSearch,
      permission: "storage.pool.read",
      run: ({ navigate, resource }) => navigate(`/storage/pools/${resource.id}`),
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
});
