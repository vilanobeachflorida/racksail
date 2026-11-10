import { Globe } from "lucide-react";
import { defineModule } from "../types";
import { m } from "./messages";

export default defineModule({
  id: "web",
  name: m("web.name"),
  nav: [
    {
      id: "sites",
      label: m("web.nav.sites"),
      icon: Globe,
      to: "/",
      order: 10,
      permission: "web.site.read",
    },
  ],
  routes: [
    { path: "/", title: m("web.sites.title"), screen: () => import("./screens/sites") },
    { path: "/sites", title: m("web.sites.title"), screen: () => import("./screens/sites") },
    { path: "/sites/new", title: m("web.new.title"), screen: () => import("./screens/new-site") },
    { path: "/sites/$siteId", title: m("web.site.title"), screen: () => import("./screens/site") },
    ...(["deploys", "logs", "domains", "settings"] as const).map((tab) => ({
      path: `/sites/$siteId/${tab}`,
      title: m("web.site.title"),
      screen: () => import("./screens/site"),
    })),
  ],
  homeCards: [
    {
      id: "sites",
      title: m("web.card.title"),
      card: () => import("./screens/card"),
      size: "medium",
      order: 20,
      permission: "web.site.read",
    },
  ],
  rest: () => import("./rest"),
});
