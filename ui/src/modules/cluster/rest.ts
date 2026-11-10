import { ListChecks, Plus, Server } from "lucide-react";
import { defineRest } from "../types";
import { m } from "./m";

export default defineRest({
  description: m("cluster.description"),
  icon: Server,
  commands: [
    {
      id: "add-server",
      label: m("cluster.commands.addServer"),
      icon: Plus,
      keywords: ["cluster", "join", "token", "node", "server", "agent"],
      permission: "cluster.server.join",
      run: ({ navigate }) => navigate("/cluster/servers/new"),
    },
    {
      id: "servers",
      label: m("cluster.commands.servers"),
      icon: Server,
      keywords: ["cluster", "health", "capacity", "offline", "version"],
      permission: "cluster.server.read",
      run: ({ navigate }) => navigate("/cluster/servers"),
    },
    {
      id: "placement",
      label: m("cluster.commands.placement"),
      icon: ListChecks,
      keywords: ["cluster", "placement", "capacity", "balance", "next account"],
      permission: "cluster.server.read",
      run: ({ navigate }) => navigate("/cluster/placement"),
    },
  ],
  assistantHints: [
    {
      id: "cluster",
      description: m("cluster.hints.module"),
      examples: [m("cluster.hints.moduleAdd"), m("cluster.hints.moduleOffline")],
    },
    {
      id: "server",
      kind: "cluster.server",
      description: m("cluster.hints.server"),
      examples: [m("cluster.hints.serverDrain"), m("cluster.hints.serverRoles")],
    },
    {
      id: "upgrade",
      kind: "cluster.server",
      action: "upgrade",
      description: m("cluster.hints.upgrade"),
      examples: [m("cluster.hints.upgradeOne")],
    },
    {
      id: "placement",
      kind: "cluster.placement",
      description: m("cluster.hints.placement"),
      examples: [m("cluster.hints.placementPanel"), m("cluster.hints.placementRegion")],
    },
  ],
});
