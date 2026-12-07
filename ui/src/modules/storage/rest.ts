import { Download, HardDrive, Plus } from "lucide-react";
import { defineRest } from "../types";
import { m } from "./ids";
import { ownerTab, routes } from "./lazy";

const go =
  (to: string) =>
  ({ navigate }: { navigate: (to: string) => void }) =>
    navigate(to);

export default defineRest({
  description: m("storage.description"),
  icon: HardDrive,
  settings: [
    {
      id: "disks",
      title: m("storage.name"),
      description: m("storage.settings.description"),
      page: () => routes().then((r) => ({ default: r.Settings })),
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
      start: true,
      run: go("/storage/pools/new"),
    },
    {
      id: "import",
      label: m("storage.command.import"),
      icon: Download,
      keywords: ["unraid", "migrate", "existing", "array"],
      permission: "storage.pool.create",
      start: true,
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
      tab: ownerTab,
      order: 50,
      permission: "storage.volume.read",
    },
  ],
});
