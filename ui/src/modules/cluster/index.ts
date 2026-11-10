// Every icon here is part of what the shell loads before it renders, so
// the module uses icons the shell or other modules load already.
import { ListChecks, Server } from "lucide-react";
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
  ],
  rest: () => import("./rest"),
});
