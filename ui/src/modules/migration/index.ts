import { Truck } from "lucide-react";
import { defineModule } from "../types";
import { m } from "./m";

export default defineModule({
  id: "migration",
  name: m("migration.name"),
  nav: [
    {
      id: "migrations",
      label: m("migration.nav.migrations"),
      icon: Truck,
      to: "/",
      order: 90,
      permission: "migration.migration.read",
    },
  ],
  // Titles are the sidebar's, a command's and the kind's words, which the
  // shell has already; the rest of the module's words load after the first
  // screen.
  routes: [
    {
      path: "/",
      title: m("migration.nav.migrations"),
      screen: () => import("./screens/migrations"),
    },
    { path: "/new", title: m("migration.commands.new"), screen: () => import("./screens/new") },
    {
      path: "/$migrationId",
      title: m("migration.kinds.migration.title"),
      screen: () => import("./screens/migration"),
    },
  ],
  homeCards: [
    {
      id: "migrations",
      title: m("migration.card.title"),
      card: () => import("./cards/migrations"),
      size: "small",
      order: 90,
      permission: "migration.migration.read",
    },
  ],
  rest: () => import("./rest"),
});
