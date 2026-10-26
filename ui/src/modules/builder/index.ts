import { Eraser, Hammer, Plus } from "lucide-react";
import { defineModule } from "../types";
import { m } from "./messages";

export default defineModule({
  id: "builder",
  name: m("builder.name"),
  description: m("builder.description"),
  icon: Hammer,
  nav: [
    {
      id: "builds",
      label: m("builder.nav.builds"),
      icon: Hammer,
      to: "/",
      permission: "builder.recipe.read",
    },
  ],
  routes: [
    { path: "/", title: m("builder.builds.title"), screen: () => import("./screens/builds") },
    { path: "/new", title: m("builder.new.title"), screen: () => import("./screens/new") },
    {
      path: "/recipes/$recipeId",
      title: m("builder.recipe.kind"),
      screen: () => import("./screens/recipe"),
    },
    {
      path: "/recipes/$recipeId/edit",
      title: m("builder.edit.title"),
      screen: () => import("./screens/edit"),
    },
  ],
  homeCards: [
    {
      id: "builds",
      title: m("builder.card.title"),
      card: () => import("./cards/builds"),
      size: "small",
      permission: "builder.recipe.read",
    },
  ],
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
