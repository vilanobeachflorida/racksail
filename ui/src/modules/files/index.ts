import { FolderOpen, KeyRound, SquareTerminal, UsersRound } from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineModule } from "../types";
import type entry from "./messages/en.json";

// What the first screen shows of the module: everything else it adds is in
// rest.ts, and the screens' words load with the first of them.
const m = messageIds<typeof entry>();

export default defineModule({
  id: "files",
  name: m("files.name"),
  nav: [
    {
      id: "files",
      label: m("files.nav.files"),
      icon: FolderOpen,
      to: "/",
      order: 1,
      permission: "files.file.read",
    },
    {
      id: "terminal",
      label: m("files.nav.terminal"),
      icon: SquareTerminal,
      to: "/terminal",
      order: 2,
      permission: "files.shell.terminal",
    },
    {
      id: "sftp",
      label: m("files.nav.sftp"),
      icon: UsersRound,
      to: "/sftp-users",
      order: 3,
      permission: "files.sftp_user.read",
    },
    {
      id: "keys",
      label: m("files.nav.keys"),
      icon: KeyRound,
      to: "/ssh-keys",
      order: 4,
      permission: "files.sftp_user.read",
    },
  ],
  routes: [
    { path: "/", title: m("files.nav.files"), screen: () => import("./screens/browser") },
    { path: "/edit", title: m("files.nav.files"), screen: () => import("./screens/editor") },
    {
      path: "/terminal",
      title: m("files.nav.terminal"),
      screen: () => import("./screens/terminal"),
    },
    {
      path: "/sftp-users",
      title: m("files.nav.sftp"),
      screen: () => import("./screens/sftp-users"),
    },
    { path: "/ssh-keys", title: m("files.nav.keys"), screen: () => import("./screens/ssh-keys") },
    {
      path: "/sessions",
      title: m("files.commands.sessions"),
      screen: () => import("./screens/sessions"),
    },
  ],
  homeCards: [
    {
      id: "files",
      title: m("files.cards.files"),
      card: () => import("./home-card"),
      size: "small",
      order: 40,
      permission: "files.file.read",
    },
  ],
  rest: () => import("./rest"),
});
