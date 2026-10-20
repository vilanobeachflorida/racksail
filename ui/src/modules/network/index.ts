import { Ban, BrickWallFire, ClockAlert, MapPin, Network, Route, Settings2 } from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineModule } from "../types";
import type messages from "./messages/en.json";

const m = messageIds<typeof messages>();

export default defineModule({
  id: "network",
  name: m("network.name"),
  description: m("network.description"),
  icon: Network,
  nav: [
    {
      id: "network",
      label: m("network.name"),
      icon: Network,
      to: "/",
      order: 10,
      permission: "network.interface.read",
    },
  ],
  routes: [
    {
      path: "/",
      title: m("network.interfaces.title"),
      screen: () => import("./screens/interfaces"),
    },
    {
      path: "/addresses",
      title: m("network.addresses.title"),
      screen: () => import("./screens/addresses"),
    },
    {
      path: "/routing",
      title: m("network.routing.title"),
      screen: () => import("./screens/routing"),
    },
    {
      path: "/firewall",
      title: m("network.firewall.title"),
      screen: () => import("./screens/firewall"),
    },
    { path: "/bans", title: m("network.bans.title"), screen: () => import("./screens/bans") },
  ],
  homeCards: [
    {
      id: "network",
      title: m("network.name"),
      card: () => import("./card"),
      order: 20,
      permission: "network.interface.read",
    },
  ],
  settings: [
    {
      id: "general",
      title: m("network.settings.page"),
      description: m("network.settings.page_description"),
      page: () => import("./settings"),
      permission: "network.settings.read",
    },
  ],
  commands: [
    {
      id: "addresses",
      label: m("network.command.addresses"),
      icon: MapPin,
      keywords: ["ip", "address", "dedicated", "reverse dns", "ptr", "blocklist", "nat"],
      permission: "network.address.read",
      run: ({ navigate }) => navigate("/network/addresses"),
    },
    {
      id: "firewall",
      label: m("network.command.firewall"),
      icon: BrickWallFire,
      keywords: ["firewall", "port", "open", "nftables", "country", "block"],
      permission: "network.firewall.read",
      run: ({ navigate }) => navigate("/network/firewall"),
    },
    {
      id: "bans",
      label: m("network.command.bans"),
      icon: Ban,
      keywords: ["ban", "unban", "brute force", "blocked address", "fail2ban"],
      permission: "network.firewall.read",
      run: ({ navigate }) => navigate("/network/bans"),
    },
    {
      id: "routing",
      label: m("network.command.routing"),
      icon: Route,
      keywords: ["route", "gateway", "policy routing", "default route"],
      permission: "network.route.read",
      run: ({ navigate }) => navigate("/network/routing"),
    },
    {
      id: "keep",
      label: m("network.command.keep"),
      icon: ClockAlert,
      keywords: ["keep", "confirm", "rollback", "network change"],
      permission: "network.settings.update",
      run: ({ navigate }) => navigate("/network"),
    },
  ],
  tabs: [
    {
      id: "addresses",
      kinds: ["core.account"],
      title: m("network.account.title"),
      tab: () => import("./account-tab"),
      order: 50,
      permission: "network.address.read",
    },
  ],
  inbox: [
    {
      codes: ["change_pending"],
      actions: () => [
        {
          id: "answer",
          label: m("network.inbox.answer"),
          icon: ClockAlert,
          permission: "network.settings.update",
          run: ({ navigate }) => navigate("/network"),
        },
      ],
    },
    {
      codes: ["rolled_back", "went_back"],
      actions: () => [
        {
          id: "settings",
          label: m("network.inbox.open_settings"),
          icon: Settings2,
          permission: "network.settings.update",
          run: ({ navigate }) => navigate("/settings/network/general"),
        },
      ],
    },
    {
      codes: ["listed", "mail_blocked"],
      actions: () => [
        {
          id: "addresses",
          label: m("network.inbox.open_addresses"),
          icon: MapPin,
          permission: "network.address.read",
          run: ({ navigate }) => navigate("/network/addresses"),
        },
      ],
    },
  ],
  overlays: [
    {
      id: "countdown",
      overlay: () => import("./overlay"),
      permission: "network.settings.update",
    },
  ],
  assistantHints: [
    {
      id: "addresses",
      kind: "network.address",
      description: m("network.hint.addresses"),
      examples: [m("network.hint.addresses.dedicate"), m("network.hint.addresses.outbound")],
      permission: "network.address.read",
    },
    {
      id: "interfaces",
      kind: "network.interface",
      description: m("network.hint.interfaces"),
      examples: [m("network.hint.interfaces.bond"), m("network.hint.interfaces.vlan")],
      permission: "network.interface.read",
    },
    {
      id: "firewall",
      kind: "network.firewall",
      description: m("network.hint.firewall"),
      examples: [m("network.hint.firewall.country"), m("network.hint.firewall.port")],
      permission: "network.firewall.read",
    },
    {
      id: "bans",
      kind: "network.firewall",
      action: "ban",
      description: m("network.hint.ban"),
      examples: [m("network.hint.ban.week"), m("network.hint.ban.why")],
      permission: "network.firewall.read",
    },
    {
      id: "routes",
      kind: "network.route",
      description: m("network.hint.routes"),
      examples: [m("network.hint.routes.source")],
      permission: "network.route.read",
    },
  ],
});
