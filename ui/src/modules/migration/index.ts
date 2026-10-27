import { Plus, Truck } from "lucide-react";
import { defineModule } from "../types";
import { m } from "./m";

const go =
  (to: string) =>
  ({ navigate }: { navigate: (to: string) => void }) =>
    navigate(to);

export default defineModule({
  id: "migration",
  name: m("migration.name"),
  description: m("migration.description"),
  icon: Truck,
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
  commands: [
    {
      id: "new-migration",
      label: m("migration.commands.new"),
      icon: Plus,
      keywords: ["migrate", "import", "cwp", "cpanel", "move", "transfer", "ssh"],
      permission: "migration.migration.create",
      run: go("/migration/new"),
    },
    {
      id: "migrations",
      label: m("migration.commands.list"),
      icon: Truck,
      keywords: ["migrate", "import", "cutover", "switch"],
      permission: "migration.migration.read",
      run: go("/migration"),
    },
  ],
  assistantHints: [
    {
      id: "migration",
      kind: "migration.migration",
      description: m("migration.hints.migration"),
      examples: [m("migration.hints.examples.cwp"), m("migration.hints.examples.warnings")],
    },
    {
      id: "cutover",
      kind: "migration.migration",
      action: "cutover",
      description: m("migration.hints.cutover"),
      examples: [m("migration.hints.examples.cutover")],
    },
  ],
});
