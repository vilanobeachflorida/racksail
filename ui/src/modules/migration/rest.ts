import { Plus, Truck } from "lucide-react";
import { defineRest } from "../types";
import { m } from "./m";

const go =
  (to: string) =>
  ({ navigate }: { navigate: (to: string) => void }) =>
    navigate(to);

export default defineRest({
  description: m("migration.description"),
  icon: Truck,
  commands: [
    {
      id: "new-migration",
      label: m("migration.commands.new"),
      icon: Plus,
      keywords: ["migrate", "import", "cwp", "cpanel", "plesk", "move", "transfer", "ssh"],
      permission: "migration.migration.create",
      start: true,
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
