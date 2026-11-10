import { Camera, FolderTree, Pencil, Plus, UserPlus, Users } from "lucide-react";
import { defineModule } from "../types";
import { kindNames, paths } from "./links";
import { m } from "./messages";

export default defineModule({
  id: "shares",
  name: m("shares.name"),
  description: m("shares.description"),
  icon: FolderTree,
  nav: [
    {
      id: "shares",
      label: m("shares.nav.shares"),
      icon: FolderTree,
      to: "/",
      order: 10,
      permission: `${kindNames.share}.read`,
    },
    {
      id: "users",
      label: m("shares.nav.users"),
      icon: Users,
      to: "/users",
      order: 20,
      permission: `${kindNames.user}.read`,
    },
  ],
  routes: [
    { path: "/", title: m("shares.title.shares"), screen: () => import("./screens/shares") },
    { path: "/shares", title: m("shares.title.shares"), screen: () => import("./screens/shares") },
    {
      path: "/shares/new",
      title: m("shares.title.new"),
      screen: () => import("./screens/share-form"),
    },
    {
      path: "/shares/$shareId",
      title: m("shares.title.share"),
      screen: () => import("./screens/share"),
    },
    {
      path: "/shares/$shareId/edit",
      title: m("shares.title.edit"),
      screen: () => import("./screens/share-form"),
    },
    { path: "/users", title: m("shares.title.users"), screen: () => import("./screens/users") },
  ],
  homeCards: [
    {
      id: "shares",
      title: m("shares.card.title"),
      card: () => import("./screens/card"),
      size: "small",
      order: 40,
      permission: `${kindNames.share}.read`,
    },
  ],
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
      run: ({ navigate }) => navigate(paths.newShare),
    },
    {
      id: "new-user",
      label: m("shares.command.newUser"),
      icon: UserPlus,
      keywords: ["share user", "samba user", "password"],
      permission: `${kindNames.user}.create`,
      run: ({ navigate }) => navigate(paths.users),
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
