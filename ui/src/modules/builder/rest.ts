import { Eraser, Hammer, Plus } from "lucide-react";
import { defineRest } from "../types";
import { m } from "./messages";

export default defineRest({
  description: m("builder.description"),
  icon: Hammer,
  settings: [
    {
      id: "cache",
      title: m("builder.cache.title"),
      description: m("builder.cache.short"),
      page: () => import("./settings/cache"),
      permission: "builder.cache.read",
    },
  ],
  commands: [
    {
      id: "new-build",
      label: m("builder.commands.newBuild"),
      icon: Plus,
      keywords: ["build", "compile", "php", "extension", "pecl", "runtime"],
      permission: "builder.recipe.create",
      start: true,
      run: ({ navigate }) => navigate("/builder/new"),
    },
    {
      id: "clean-cache",
      label: m("builder.commands.cache"),
      icon: Eraser,
      keywords: ["build cache", "disk space", "clean up"],
      permission: "builder.cache.read",
      run: ({ navigate }) => navigate("/settings/builder/cache"),
    },
  ],
  tabs: [
    {
      id: "runtime",
      kinds: ["web.site"],
      title: m("builder.site.tab"),
      tab: () => import("./tabs/site-runtime"),
      permission: "builder.recipe.read",
    },
  ],
  resourceCommands: [
    {
      id: "edit-build",
      kinds: ["builder.recipe"],
      label: m("builder.commands.edit"),
      icon: Hammer,
      keywords: ["extensions", "version"],
      permission: "builder.recipe.update",
      run: ({ navigate, resource }) => navigate(`/builder/recipes/${resource.id}/edit`),
    },
  ],
  assistantHints: [
    {
      id: "recipe",
      kind: "builder.recipe",
      description: m("builder.hints.recipe"),
      examples: [m("builder.hints.oldPhp"), m("builder.hints.why")],
    },
    {
      id: "rollback",
      kind: "builder.recipe",
      action: "rollback",
      description: m("builder.hints.rollback"),
      examples: [m("builder.hints.goBack")],
    },
    {
      id: "site",
      kind: "web.site",
      description: m("builder.hints.site"),
      examples: [m("builder.hints.addExtension")],
    },
  ],
});
