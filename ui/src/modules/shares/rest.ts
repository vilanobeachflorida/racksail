import { Camera, FolderTree, Pencil, Plus, UserPlus, Users } from "lucide-react";
import { defineRest } from "../types";
import { kindNames, paths } from "./links";
import { m } from "./messages";

export default defineRest({
  description: m("shares.description"),
  icon: FolderTree,
  settings: [
    {
      id: "general",
      title: m("shares.settings.title"),
      description: m("shares.settings.description"),
      page: () => import("./screens/settings"),
      permission: "core.module.read",
    },
  ],
  commands: [
    {
      id: "new-share",
      label: m("shares.command.newShare"),
      icon: Plus,
      keywords: ["smb", "samba", "nfs", "webdav", "folder", "nas", "time machine"],
      permission: `${kindNames.share}.create`,
      start: true,
      run: ({ navigate }) => navigate(paths.newShare),
    },
    {
      id: "new-user",
      label: m("shares.command.newUser"),
      icon: UserPlus,
      keywords: ["share user", "samba user", "password"],
      permission: `${kindNames.user}.create`,
      start: true,
      run: ({ navigate }) => navigate(paths.newUser),
    },
    {
      id: "shares",
      label: m("shares.command.shares"),
      icon: FolderTree,
      keywords: ["smb", "nfs", "webdav", "file sharing"],
      permission: `${kindNames.share}.read`,
      run: ({ navigate }) => navigate(paths.shares),
    },
    {
      id: "users",
      label: m("shares.command.users"),
      icon: Users,
      keywords: ["share users", "groups"],
      permission: `${kindNames.user}.read`,
      run: ({ navigate }) => navigate(paths.users),
    },
  ],
  resourceCommands: [
    {
      id: "snapshot",
      kinds: [kindNames.share],
      label: m("shares.command.snapshot"),
      icon: Camera,
      keywords: ["previous versions", "backup"],
      permission: `${kindNames.share}.snapshot`,
      run: ({ navigate, resource }) => navigate(paths.share(resource.id)),
    },
    {
      id: "edit",
      kinds: [kindNames.share],
      label: m("shares.command.edit"),
      icon: Pencil,
      permission: `${kindNames.share}.update`,
      run: ({ navigate, resource }) => navigate(paths.editShare(resource.id)),
    },
  ],
  tabs: [
    {
      id: "pool-shares",
      kinds: ["storage.pool"],
      title: m("shares.tabs.poolShares"),
      tab: () => import("./tabs/pool"),
      order: 40,
      permission: `${kindNames.share}.read`,
    },
  ],
  assistantHints: [
    {
      id: "module",
      description: m("shares.hint.module"),
      examples: [m("shares.hint.module.example1"), m("shares.hint.module.example2")],
    },
    {
      id: "share",
      kind: kindNames.share,
      description: m("shares.hint.share"),
      examples: [m("shares.hint.share.example1"), m("shares.hint.share.example2")],
    },
    {
      id: "snapshot",
      kind: kindNames.share,
      action: "snapshot",
      description: m("shares.hint.snapshot"),
      examples: [m("shares.hint.snapshot.example1")],
      permission: `${kindNames.share}.snapshot`,
    },
    {
      id: "user",
      kind: kindNames.user,
      description: m("shares.hint.user"),
      examples: [m("shares.hint.user.example1")],
    },
  ],
});
