import { ArchiveRestore, ListChecks, Plus, Server, Truck } from "lucide-react";
import { defineRest } from "../types";
import { m } from "./m";

export default defineRest({
  description: m("cluster.description"),
  icon: Server,
  settings: [
    {
      id: "placement",
      title: m("cluster.settings.placement"),
      description: m("cluster.settings.placementHelp"),
      page: () => import("./screens/placement-settings"),
      permission: "cluster.server.read",
    },
  ],
  tabs: [
    {
      id: "server",
      kinds: ["core.account"],
      title: m("cluster.tabs.server"),
      tab: () => import("./account-tab"),
      order: 60,
      permission: "cluster.server.read",
    },
  ],
  commands: [
    {
      id: "add-server",
      label: m("cluster.commands.addServer"),
      icon: Plus,
      keywords: ["cluster", "join", "token", "node", "server", "agent"],
      permission: "cluster.server.join",
      start: true,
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
    {
      id: "moves",
      label: m("cluster.commands.moves"),
      icon: Truck,
      keywords: ["cluster", "move", "migrate", "cutover", "transfer"],
      permission: "cluster.move.read",
      run: ({ navigate }) => navigate("/cluster/moves"),
    },
    {
      id: "move-account",
      label: m("cluster.commands.moveAccount"),
      icon: Truck,
      keywords: ["cluster", "move", "migrate", "rebalance", "account"],
      permission: "cluster.move.create",
      start: true,
      run: ({ navigate }) => navigate("/cluster/moves"),
    },
    {
      id: "standby",
      label: m("cluster.commands.standby"),
      icon: ArchiveRestore,
      keywords: ["cluster", "standby", "failover", "failback", "replica", "litestream", "promote"],
      permission: "cluster.standby.read",
      run: ({ navigate }) => navigate("/cluster/standby"),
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
    {
      id: "move",
      kind: "cluster.move",
      description: m("cluster.hints.move"),
      examples: [m("cluster.hints.moveStart"), m("cluster.hints.moveCutover")],
    },
    {
      id: "standby",
      kind: "cluster.standby",
      description: m("cluster.hints.standby"),
      examples: [m("cluster.hints.standbyAdd"), m("cluster.hints.standbyFailover")],
    },
    {
      id: "panel-standby",
      kind: "cluster.panel_standby",
      description: m("cluster.hints.panelStandby"),
      examples: [m("cluster.hints.panelStandbySetUp")],
    },
    {
      id: "panel-standby-ship",
      kind: "cluster.panel_standby",
      action: "ship",
      description: m("cluster.hints.panelStandbyShip"),
      examples: [m("cluster.hints.panelStandbyShipNow")],
    },
  ],
});
