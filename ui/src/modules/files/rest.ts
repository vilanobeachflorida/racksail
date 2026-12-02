import {
  FolderOpen,
  History,
  KeyRound,
  ShieldCheck,
  SquareTerminal,
  Trash2,
  UserRoundPlus,
} from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineRest } from "../types";
import type entry from "./messages/en.json";
import type messages from "./messages/rest/en.json";
import { kindNames, paths } from "./paths";

const m = messageIds<typeof entry & typeof messages>();

/** The account a resource belongs to: an account's own ID, or its scope's. */
function accountOf(resource: {
  id: string;
  kind: string;
  scope?: { level?: string; id?: string };
}): string {
  return resource.kind === "core.account" ? resource.id : (resource.scope?.id ?? "");
}

export default defineRest({
  description: m("files.description"),
  icon: FolderOpen,
  settings: [
    {
      id: "general",
      title: m("files.settings.title"),
      description: m("files.settings.description"),
      page: () => import("./settings"),
      permission: "core.module.read",
    },
  ],
  commands: [
    {
      id: "browse",
      label: m("files.commands.browse"),
      icon: FolderOpen,
      keywords: ["file manager", "upload", "edit", "folder"],
      permission: "files.file.read",
      run: ({ navigate }) => navigate(paths.files),
    },
    {
      id: "terminal",
      label: m("files.commands.terminal"),
      icon: SquareTerminal,
      keywords: ["shell", "ssh", "console", "bash"],
      permission: "files.shell.terminal",
      run: ({ navigate }) => navigate(paths.terminal),
    },
    {
      id: "root-terminal",
      label: m("files.commands.rootTerminal"),
      icon: ShieldCheck,
      keywords: ["root", "sudo", "shell", "console"],
      permission: "files.terminal.root",
      run: ({ navigate }) => navigate(`${paths.terminal}?root=true`),
    },
    {
      id: "new-sftp-user",
      label: m("files.commands.newSftpUser"),
      icon: UserRoundPlus,
      keywords: ["ftp", "sftp", "upload", "designer"],
      permission: "files.sftp_user.create",
      start: true,
      run: ({ navigate }) => navigate(paths.sftpUsers),
    },
    {
      id: "keys",
      label: m("files.commands.keys"),
      icon: KeyRound,
      keywords: ["ssh", "public key", "authorized_keys"],
      permission: "files.sftp_user.read",
      run: ({ navigate }) => navigate(paths.keys),
    },
    {
      id: "sessions",
      label: m("files.commands.sessions"),
      icon: History,
      keywords: ["audit", "terminal", "who"],
      permission: "files.session.read",
      run: ({ navigate }) => navigate(paths.sessions),
    },
    {
      id: "trash",
      label: m("files.commands.trash"),
      icon: Trash2,
      keywords: ["deleted", "restore", "recycle"],
      permission: "files.file.read",
      run: ({ navigate }) => navigate(`${paths.files}?view=trash`),
    },
  ],
  tabs: [
    {
      id: "files",
      kinds: ["core.account"],
      title: m("files.tabs.files"),
      tab: () => import("./tabs/account-files"),
      order: 30,
      permission: "files.file.read",
    },
    {
      id: "keys",
      kinds: ["core.account"],
      title: m("files.tabs.keys"),
      tab: () => import("./tabs/account-keys"),
      order: 31,
      permission: "files.sftp_user.read",
    },
    {
      id: "terminals",
      kinds: ["core.account"],
      title: m("files.tabs.terminals"),
      tab: () => import("./tabs/account-terminals"),
      order: 32,
      permission: "files.session.read",
    },
    {
      id: "site-files",
      kinds: ["web.site"],
      title: m("files.tabs.files"),
      tab: () => import("./tabs/site-files"),
      order: 40,
      permission: "files.file.read",
    },
    {
      id: "terminal",
      kinds: [kindNames.shell],
      title: m("files.tabs.terminal"),
      tab: () => import("./tabs/shell-terminal"),
      order: 1,
      permission: "files.shell.terminal",
    },
  ],
  resourceCommands: [
    {
      id: "browse",
      kinds: ["core.account", "web.site"],
      label: m("files.commands.browseResource"),
      icon: FolderOpen,
      keywords: ["files", "upload", "edit"],
      permission: "files.file.read",
      run: ({ navigate, resource }) => {
        const name = (resource.spec as { name?: string } | undefined)?.name;
        const path =
          resource.kind === "web.site" && name
            ? `&path=${encodeURIComponent(`sites/${name}`)}`
            : "";
        navigate(`${paths.files}?account=${encodeURIComponent(accountOf(resource))}${path}`);
      },
    },
    {
      id: "terminal",
      kinds: ["core.account", kindNames.shell],
      label: m("files.commands.terminalResource"),
      icon: SquareTerminal,
      keywords: ["shell", "ssh", "console"],
      permission: "files.shell.terminal",
      run: ({ navigate, resource }) =>
        navigate(`${paths.terminal}?account=${encodeURIComponent(accountOf(resource))}`),
    },
  ],
  assistantHints: [
    {
      id: "module",
      description: m("files.hints.module"),
      examples: [m("files.hints.module.example1"), m("files.hints.module.example2")],
    },
    {
      id: "sftp",
      kind: kindNames.sftpUser,
      description: m("files.hints.sftp"),
      examples: [m("files.hints.sftp.example1"), m("files.hints.sftp.example2")],
    },
    {
      id: "shell",
      kind: kindNames.shell,
      description: m("files.hints.shell"),
      examples: [m("files.hints.shell.example1"), m("files.hints.shell.example2")],
    },
    {
      id: "account",
      kind: "core.account",
      description: m("files.hints.account"),
      examples: [m("files.hints.account.example1")],
    },
  ],
});
