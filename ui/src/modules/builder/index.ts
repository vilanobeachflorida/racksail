import { Hammer } from "lucide-react";
import { defineModule } from "../types";
import { m } from "./messages";

export default defineModule({
  id: "builder",
  name: m("builder.name"),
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
    // The recipes' own address for a new one, as the shell's "New recipe" opens it.
    { path: "/recipes/new", title: m("builder.new.title"), screen: () => import("./screens/new") },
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
  rest: () => import("./rest"),
});
