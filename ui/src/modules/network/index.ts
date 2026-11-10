import { Network } from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineModule } from "../types";
import type messages from "./messages/en.json";

const m = messageIds<typeof messages>();

export default defineModule({
  id: "network",
  name: m("network.name"),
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
  rest: () => import("./rest"),
});
