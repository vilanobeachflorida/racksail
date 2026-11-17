// The entry is part of what the shell loads before it renders, so it holds
// only what the first screen shows of the module: its rail, its routes and
// its home card, whose screens load through lazy.ts. Everything else is in
// rest.ts.
import { Activity, Bell, HeartPulse, History, ScrollText, ShieldAlert } from "lucide-react";
import { defineModule } from "../types";
import { m } from "./ids";

type Routes = typeof import("./routes");

const lazy = () => import("./lazy");

const screen = (name: keyof Routes) => () =>
  lazy()
    .then((l) => l.routes())
    .then((routes) => ({ default: routes[name] }));

export default defineModule({
  id: "monitoring",
  name: m("monitoring.name"),
  nav: [
    // The rail keeps an entry lit while any screen below it shows, so the
    // first one is named for the whole module.
    { id: "overview", label: m("monitoring.nav.overview"), icon: Activity, to: "/", order: 1 },
    {
      id: "services",
      label: m("monitoring.nav.services"),
      icon: HeartPulse,
      to: "/services",
      order: 2,
    },
    {
      id: "timeline",
      label: m("monitoring.nav.timeline"),
      icon: History,
      to: "/timeline",
      order: 3,
    },
    { id: "logs", label: m("monitoring.nav.logs"), icon: ScrollText, to: "/logs", order: 4 },
    {
      id: "alerts",
      label: m("monitoring.nav.alerts"),
      icon: Bell,
      to: "/alerts",
      order: 5,
      permission: "monitoring.alert_rule.read",
    },
    {
      id: "security",
      label: m("monitoring.nav.security"),
      icon: ShieldAlert,
      to: "/security",
      order: 6,
      permission: "monitoring.server.read",
    },
  ],
  routes: [
    { path: "/", title: m("monitoring.nav.overview"), screen: screen("Overview") },
    { path: "/services", title: m("monitoring.nav.services"), screen: screen("Services") },
    { path: "/timeline", title: m("monitoring.nav.timeline"), screen: screen("Timeline") },
    { path: "/logs", title: m("monitoring.nav.logs"), screen: screen("Logs") },
    { path: "/alerts", title: m("monitoring.nav.alerts"), screen: screen("Alerts") },
    { path: "/security", title: m("monitoring.nav.security"), screen: screen("Security") },
  ],
  homeCards: [
    {
      id: "health",
      title: m("monitoring.card.title"),
      card: () => lazy().then((l) => l.card()),
      size: "medium",
      order: 10,
    },
  ],
  rest: () => import("./rest"),
});
