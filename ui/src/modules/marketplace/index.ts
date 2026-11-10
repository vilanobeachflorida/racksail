import { Library, PackageCheck, Store } from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineModule } from "../types";
import type messages from "./messages/en.json";

// The entry loads with the shell, so it only names the shell's words.
const m = messageIds<typeof messages>();

export default defineModule({
  id: "marketplace",
  name: m("marketplace.name"),
  nav: [
    { id: "browse", label: m("marketplace.nav.browse"), icon: Store, to: "/", order: 60 },
    {
      id: "installed",
      label: m("marketplace.nav.installed"),
      icon: PackageCheck,
      to: "/installed",
      order: 61,
    },
    {
      id: "catalogs",
      label: m("marketplace.nav.catalogs"),
      icon: Library,
      to: "/catalogs",
      order: 62,
      permission: "core.catalog.read",
    },
  ],
  routes: [
    { path: "/", title: m("marketplace.browse.title"), screen: () => import("./screens/browse") },
    {
      path: "/items/$catalog/$item",
      title: m("marketplace.item.title"),
      screen: () => import("./screens/item"),
    },
    {
      path: "/items/$catalog/$item/install",
      title: m("marketplace.install.title"),
      screen: () => import("./screens/install"),
    },
    {
      path: "/installed",
      title: m("marketplace.installed.title"),
      screen: () => import("./screens/installed"),
    },
    {
      path: "/installed/$installationId",
      title: m("marketplace.installation.title"),
      screen: () => import("./screens/installation"),
    },
    {
      path: "/catalogs",
      title: m("marketplace.catalogs.title"),
      screen: () => import("./screens/catalogs"),
    },
  ],
  homeCards: [
    {
      id: "installed",
      title: m("marketplace.card.title"),
      card: () => import("./cards/installed"),
      size: "small",
      order: 60,
    },
  ],
  rest: () => import("./rest"),
});
