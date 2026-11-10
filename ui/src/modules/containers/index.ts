import { Container } from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineModule } from "../types";
import type entry from "./messages/en.json";

// What the first screen shows of the module: everything else it adds is in
// rest.ts, and the screens' words load with the first of them.
const m = messageIds<typeof entry>();

const apps = () => import("./screens").then((s) => ({ default: s.AppsScreen }));
const install = () => import("./screens").then((s) => ({ default: s.InstallScreen }));
const appScreen = () => import("./screens").then((s) => ({ default: s.AppScreen }));
const stackScreen = () => import("./screens").then((s) => ({ default: s.StackScreen }));

export default defineModule({
  id: "containers",
  name: m("containers.name"),
  nav: [
    {
      id: "apps",
      label: m("containers.nav.apps"),
      icon: Container,
      to: "/",
      permission: "containers.app.read",
    },
  ],
  // An app's and a stack's own screens take the paths of the generic ones,
  // and their new forms the install screen.
  routes: [
    { path: "/", title: m("containers.route.apps"), screen: apps },
    { path: "/install", title: m("containers.route.install"), screen: install },
    { path: "/apps/new", title: m("containers.route.install"), screen: install },
    { path: "/apps/$appId", title: m("containers.route.app"), screen: appScreen },
    { path: "/apps/$appId/edit", title: m("containers.route.app"), screen: appScreen },
    {
      path: "/stacks/new",
      title: m("containers.route.addStack"),
      screen: install,
    },
    {
      path: "/stacks/$stackId",
      title: m("containers.route.stack"),
      screen: stackScreen,
    },
    {
      path: "/stacks/$stackId/edit",
      title: m("containers.route.stack"),
      screen: stackScreen,
    },
  ],
  homeCards: [
    {
      id: "apps",
      title: m("containers.card.title"),
      card: () => import("./home-card"),
      size: "small",
      permission: "containers.app.read",
    },
  ],
  rest: () => import("./rest"),
});
