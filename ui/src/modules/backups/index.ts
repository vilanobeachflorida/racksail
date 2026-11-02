import { ArchiveRestore, HardDriveUpload, History, KeyRound, Package, Plus } from "lucide-react";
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

export default defineModule({
  id: "backups",
  name: m("backups.name"),
  description: m("backups.description"),
  icon: ArchiveRestore,
  nav: [
    // The rail keeps an entry lit while any screen below it shows.
    { id: "overview", label: m("backups.name"), icon: ArchiveRestore, to: "/", order: 1 },
    {
      id: "restore",
      label: m("backups.nav.restore"),
      icon: History,
      to: "/restore",
      order: 2,
      permission: "backups.point.read",
    },
  ],
  // Titles are the rail's words, which the shell has already; each screen
  // names itself in the breadcrumb once its words load.
  routes: [
    { path: "/", title: m("backups.name"), screen: screen("Overview") },
    { path: "/restore", title: m("backups.nav.restore"), screen: screen("Browser") },
    { path: "/restores", title: m("backups.nav.restore"), screen: screen("Restores") },
    { path: "/policies", title: m("backups.name"), screen: screen("Policies") },
    { path: "/policies/new", title: m("backups.command.policy"), screen: screen("NewPolicy") },
    { path: "/policies/$id", title: m("backups.name"), screen: screen("Policy") },
    { path: "/policies/$id/edit", title: m("backups.name"), screen: screen("EditPolicy") },
    { path: "/destinations", title: m("backups.name"), screen: screen("Destinations") },
    {
      path: "/destinations/new",
      title: m("backups.command.destination"),
      screen: screen("NewDestination"),
    },
    { path: "/destinations/$id", title: m("backups.name"), screen: screen("Destination") },
    { path: "/tests", title: m("backups.name"), screen: screen("Tests") },
    { path: "/key", title: m("backups.command.key"), screen: screen("Key") },
    { path: "/archives", title: m("backups.command.archive"), screen: screen("Archives") },
    { path: "/server", title: m("backups.name"), screen: screen("ServerRestore") },
  ],
  homeCards: [
    {
      id: "backups",
      title: m("backups.name"),
      card: () => lazy().then((l) => l.card()),
      size: "small",
      order: 30,
      permission: "backups.point.read",
    },
  ],
  settings: [
    {
      id: "backups",
      title: m("backups.name"),
      page: screen("Settings"),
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
      run: go("/backups/destinations/new"),
    },
    {
      id: "policy",
      label: m("backups.command.policy"),
      icon: Plus,
      keywords: ["schedule", "nightly", "retention", "backup policy"],
      permission: "backups.policy.create",
      run: go("/backups/policies/new"),
    },
    {
      id: "archive",
      label: m("backups.command.archive"),
      icon: Package,
      keywords: ["export", "download", "move", "migrate", "archive"],
      permission: "backups.archive.create",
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
      tab: () => lazy().then((l) => l.tab()),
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
