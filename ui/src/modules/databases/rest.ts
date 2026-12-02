import { AppWindow, Database, KeyRound, Plus, Server } from "lucide-react";
import { createApiClient } from "@/lib/api/client";
import { messageIds } from "@/lib/messages";
import { defineRest } from "../types";
import { kindNames, openInAdminer, paths } from "./links";
import type entry from "./messages/en.json";
import type messages from "./messages/rest/en.json";

const m = messageIds<typeof entry & typeof messages>();

export default defineRest({
  description: m("databases.description"),
  icon: Database,
  settings: [
    {
      id: "general",
      title: m("databases.settings.title"),
      description: m("databases.settings.description"),
      page: () => import("./settings"),
      permission: "core.module.read",
    },
  ],
  commands: [
    {
      id: "new-database",
      label: m("databases.command.newDatabase"),
      icon: Plus,
      keywords: ["create", "mysql", "mariadb", "postgresql", "sql"],
      permission: "databases.database.create",
      start: true,
      run: ({ navigate }) => navigate(paths.newDatabase),
    },
    {
      id: "new-user",
      label: m("databases.command.newUser"),
      icon: KeyRound,
      keywords: ["create", "login", "grant"],
      permission: "databases.user.create",
      start: true,
      run: ({ navigate }) => navigate(`${paths.users}/new`),
    },
    {
      id: "new-server",
      label: m("databases.command.newServer"),
      icon: Server,
      keywords: ["create", "engine", "valkey", "redis", "memcached", "percona"],
      permission: "databases.server.create",
      start: true,
      run: ({ navigate }) => navigate(`${paths.servers}/new`),
    },
    {
      id: "servers",
      label: m("databases.command.servers"),
      icon: Server,
      keywords: ["engines", "slow queries"],
      permission: "databases.server.read",
      run: ({ navigate }) => navigate(paths.servers),
    },
  ],
  tabs: [
    {
      id: "server-connect",
      kinds: [kindNames.server],
      title: m("databases.tab.serverConnect"),
      tab: () => import("./server-connect"),
      order: 1,
    },
    {
      id: "slow-queries",
      kinds: [kindNames.server],
      title: m("databases.tab.slowQueries"),
      tab: () => import("./slow-queries"),
      order: 2,
    },
    {
      id: "switch-engine",
      kinds: [kindNames.server],
      title: m("databases.tab.switchEngine"),
      tab: () => import("./switch-engine"),
      order: 3,
      permission: "databases.server.switch_engine",
    },
    {
      id: "connect",
      kinds: [kindNames.database],
      title: m("databases.tab.connect"),
      tab: () => import("./connect"),
      order: 1,
    },
    {
      id: "password",
      kinds: [kindNames.user],
      title: m("databases.tab.password"),
      tab: () => import("./password"),
      order: 1,
    },
    {
      id: "site-databases",
      kinds: ["web.site"],
      title: m("databases.tab.siteDatabases"),
      tab: () => import("./site-databases"),
      order: 20,
      permission: "databases.database.read",
    },
  ],
  resourceCommands: [
    {
      id: "adminer",
      kinds: [kindNames.database],
      label: m("databases.command.adminer"),
      icon: AppWindow,
      keywords: ["adminer", "phpmyadmin", "sql", "browse"],
      permission: "databases.database.adminer",
      // The command bar has no client of its own to give, so this uses the
      // panel's, as the app makes it.
      run: async ({ resource }) => {
        await openInAdminer(createApiClient(), resource.id);
      },
    },
    {
      id: "rotate-password",
      kinds: [kindNames.user],
      label: m("databases.command.rotatePassword"),
      icon: KeyRound,
      permission: "databases.user.update",
      run: ({ navigate, resource }) => navigate(paths.user(resource.id)),
    },
    {
      id: "slow-queries",
      kinds: [kindNames.server],
      label: m("databases.command.slowQueries"),
      icon: Server,
      run: ({ navigate, resource }) => navigate(paths.server(resource.id)),
    },
  ],
  inbox: [
    {
      codes: ["quota_warning", "write_locked"],
      actions: (item) =>
        item.subject
          ? [
              {
                id: "raise-quota",
                label: m("databases.inbox.raiseQuota"),
                permission: "databases.database.update",
                run: ({ navigate }) => navigate(`${paths.database(item.subject ?? "")}/edit`),
              },
            ]
          : [],
    },
  ],
  assistantHints: [
    {
      id: "module",
      description: m("databases.hint.module"),
      examples: [m("databases.hint.module.example1"), m("databases.hint.module.example2")],
    },
    {
      id: "server",
      kind: kindNames.server,
      description: m("databases.hint.server"),
      examples: [m("databases.hint.server.example1"), m("databases.hint.server.example2")],
    },
    {
      id: "switch",
      kind: kindNames.server,
      action: "switch_engine",
      description: m("databases.hint.switch"),
      examples: [m("databases.hint.switch.example1")],
      permission: "databases.server.switch_engine",
    },
    {
      id: "database",
      kind: kindNames.database,
      description: m("databases.hint.database"),
      examples: [m("databases.hint.database.example1"), m("databases.hint.database.example2")],
    },
    {
      id: "user",
      kind: kindNames.user,
      description: m("databases.hint.user"),
      examples: [m("databases.hint.user.example1")],
    },
  ],
});
