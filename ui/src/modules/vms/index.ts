import { MonitorCog } from "lucide-react";
import { defineModule } from "../types";
import { m } from "./m";

export default defineModule({
  id: "vms",
  name: m("vms.name"),
  nav: [
    {
      id: "machines",
      label: m("vms.nav.machines"),
      icon: MonitorCog,
      to: "/",
      permission: "vms.machine.read",
    },
  ],
  routes: [
    { path: "/", title: m("vms.machines.title"), screen: () => import("./screens/machines") },
    {
      path: "/machines",
      title: m("vms.machines.title"),
      screen: () => import("./screens/machines"),
    },
    { path: "/machines/new", title: m("vms.wizard.title"), screen: () => import("./screens/new") },
    {
      path: "/machines/$id",
      title: m("vms.machine.title"),
      screen: () => import("./screens/machine"),
    },
    {
      path: "/machines/$id/edit",
      title: m("vms.settings.title"),
      screen: () => import("./screens/edit"),
    },
    { path: "/isos", title: m("vms.isos.title"), screen: () => import("./screens/isos") },
    {
      path: "/isos/new",
      title: m("vms.isos.addHeading"),
      screen: () => import("./screens/isos-new"),
    },
    { path: "/host", title: m("vms.host.title"), screen: () => import("./screens/host") },
  ],
  homeCards: [
    {
      id: "machines",
      title: m("vms.cards.machines"),
      card: () => import("./cards/machines"),
      size: "small",
      permission: "vms.machine.read",
    },
  ],
  rest: () => import("./rest"),
});
