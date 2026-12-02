import { ArchiveRestore, HardDriveUpload, History, KeyRound, Package, Plus } from "lucide-react";
import { defineRest } from "../types";
import { m } from "./ids";
import { routes, tab } from "./lazy";

const go =
  (to: string) =>
  ({ navigate }: { navigate: (to: string) => void }) =>
    navigate(to);

// The kinds whose resources hold data the modules back up, which get a tab
// with their restore points and a command to restore them.
const dataKinds = [
  "core.account",
  "web.site",
  "databases.database",
  "mail.mailbox",
  "dns.zone",
  "containers.app",
  "vms.machine",
  "shares.share",
  "storage.volume",
];

export default defineRest({
  description: m("backups.description"),
  icon: ArchiveRestore,
  settings: [
    {
      id: "backups",
      title: m("backups.name"),
      page: () => routes().then((r) => ({ default: r.Settings })),
      permission: "core.module.update",
    },
  ],
  commands: [
    {
      id: "restore",
      label: m("backups.command.restore"),
      icon: History,
      keywords: ["restore", "undo", "snapshot", "point in time", "recover", "time machine"],
      permission: "backups.point.read",
      start: true,
      run: go("/backups/restore"),
    },
    {
      id: "key",
      label: m("backups.command.key"),
      icon: KeyRound,
      keywords: ["key ceremony", "recovery key", "rotate", "encryption"],
      permission: "backups.destination.key",
      run: go("/backups/key"),
    },
    {
      id: "destination",
      label: m("backups.command.destination"),
      icon: HardDriveUpload,
      keywords: ["restic", "s3", "sftp", "b2", "backblaze", "rest-server", "offsite"],
      permission: "backups.destination.create",
      start: true,
      run: go("/backups/destinations/new"),
    },
    {
      id: "policy",
      label: m("backups.command.policy"),
      icon: Plus,
      keywords: ["schedule", "nightly", "retention", "backup policy"],
      permission: "backups.policy.create",
      start: true,
      run: go("/backups/policies/new"),
    },
    {
      id: "archive",
      label: m("backups.command.archive"),
      icon: Package,
      keywords: ["export", "download", "move", "migrate", "archive"],
      permission: "backups.archive.create",
      start: true,
      run: go("/backups/archives"),
    },
  ],
  resourceCommands: [
    {
      id: "restore",
      kinds: dataKinds,
      label: m("backups.command.restoreThis"),
      icon: History,
      keywords: ["restore", "backup", "snapshot", "undo"],
      permission: "backups.point.read",
      run: ({ navigate, kind, resource }) =>
        navigate(
          kind === "core.account"
            ? `/backups/restore?account=${encodeURIComponent(resource.id)}`
            : `/backups/restore?resource=${encodeURIComponent(resource.id)}`,
        ),
    },
  ],
  tabs: [
    {
      id: "points",
      kinds: dataKinds,
      title: m("backups.tab"),
      tab,
      order: 60,
      permission: "backups.point.read",
    },
  ],
  inbox: [
    {
      codes: ["backup_failed", "check_failed", "test_failed", "replica_failed", "setup"],
      actions: () => [{ id: "open", label: m("backups.inbox.open"), run: go("/backups") }],
    },
    {
      codes: ["key_rotation_due"],
      actions: () => [
        {
          id: "key",
          label: m("backups.inbox.key"),
          icon: KeyRound,
          permission: "backups.destination.key",
          run: go("/backups/key"),
        },
      ],
    },
  ],
  assistantHints: [
    {
      id: "backups",
      description: m("backups.hint.module"),
      examples: [m("backups.hint.module.example")],
      permission: "backups.point.read",
    },
    {
      id: "restore",
      kind: "backups.restore",
      description: m("backups.hint.restore"),
      examples: [m("backups.hint.restore.example")],
      permission: "backups.restore.create",
    },
  ],
});
