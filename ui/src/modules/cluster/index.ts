// Every icon here is part of what the shell loads before it renders, so
// the module uses icons the shell or other modules load already.
import { ArchiveRestore, ListChecks, Server, Truck } from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineModule } from "../types";
import type messages from "./messages/en.json";

const m = messageIds<typeof messages>();

export default defineModule({
  id: "cluster",
  name: m("cluster.name"),
  nav: [
    {
      id: "servers",
      label: m("cluster.nav.servers"),
      icon: Server,
      to: "/servers",
      order: 0,
      permission: "cluster.server.read",
    },
    {
      id: "placement",
      label: m("cluster.nav.placement"),
      icon: ListChecks,
      to: "/placement",
      order: 1,
      permission: "cluster.server.read",
    },
    {
      id: "moves",
      label: m("cluster.nav.moves"),
      icon: Truck,
      to: "/moves",
      order: 2,
      permission: "cluster.move.read",
    },
    {
      id: "standby",
      label: m("cluster.nav.standby"),
      icon: ArchiveRestore,
      to: "/standby",
      order: 3,
      permission: "cluster.standby.read",
    },
  ],
  routes: [
    { path: "/", title: m("cluster.nav.servers"), screen: () => import("./screens/servers") },
    {
      path: "/servers",
      title: m("cluster.nav.servers"),
      screen: () => import("./screens/servers"),
    },
    { path: "/servers/new", title: m("cluster.route.add"), screen: () => import("./screens/add") },
    {
      path: "/servers/$id",
      title: m("cluster.route.server"),
      screen: () => import("./screens/server"),
    },
    {
      path: "/placement",
      title: m("cluster.nav.placement"),
      screen: () => import("./screens/placement"),
    },
    { path: "/moves", title: m("cluster.nav.moves"), screen: () => import("./screens/moves") },
    {
      path: "/standby",
      title: m("cluster.nav.standby"),
      screen: () => import("./screens/standby"),
    },
  ],
  homeCards: [
    {
      id: "cluster",
      title: m("cluster.name"),
      card: () => import("./card"),
      size: "small",
      order: 40,
      permission: "cluster.server.read",
    },
  ],
  rest: () => import("./rest"),
});
