import { Database, KeyRound, LayoutDashboard, Server } from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineModule } from "../types";
import type messages from "./messages/en.json";

const m = messageIds<typeof messages>();

export default defineModule({
  id: "databases",
  name: m("databases.name"),
  nav: [
    // The rail keeps an entry lit while any screen below it shows, so the
    // first one is named for the whole module.
    {
      id: "overview",
      label: m("databases.nav.overview"),
      icon: LayoutDashboard,
      to: "/",
      order: 1,
    },
    {
      id: "servers",
      label: m("databases.nav.servers"),
      icon: Server,
      to: "/servers",
      order: 2,
      permission: "databases.server.read",
    },
    {
      id: "databases",
      label: m("databases.nav.databases"),
      icon: Database,
      to: "/databases",
      order: 3,
      permission: "databases.database.read",
    },
    {
      id: "users",
      label: m("databases.nav.users"),
      icon: KeyRound,
      to: "/users",
      order: 4,
      permission: "databases.user.read",
    },
  ],
  routes: [
    { path: "/", title: m("databases.overview.title"), screen: () => import("./overview") },
    { path: "/new", title: m("databases.new.title"), screen: () => import("./new-database") },
  ],
  homeCards: [
    {
      id: "summary",
      title: m("databases.home.title"),
      card: () => import("./home-card"),
      size: "small",
      order: 30,
      permission: "databases.database.read",
    },
  ],
  rest: () => import("./rest"),
});
