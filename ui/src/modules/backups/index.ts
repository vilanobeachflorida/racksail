import { ArchiveRestore, History } from "lucide-react";
import { defineModule } from "../types";
import { m } from "./ids";

type Routes = typeof import("./routes");

const lazy = () => import("./lazy");

const screen = (name: keyof Routes) => () =>
  lazy()
    .then((l) => l.routes())
    .then((routes) => ({ default: routes[name] }));

export default defineModule({
  id: "backups",
  name: m("backups.name"),
  nav: [
    // The rail keeps an entry lit while any screen below it shows.
    { id: "overview", label: m("backups.name"), icon: ArchiveRestore, to: "/", order: 1 },
    {
      id: "restore",
      label: m("backups.nav.restore"),
      icon: History,
      to: "/restore",
      order: 2,
      permission: "backups.point.read",
    },
  ],
  // Titles are the rail's words, which the shell has already; each screen
  // names itself in the breadcrumb once its words load.
  routes: [
    { path: "/", title: m("backups.name"), screen: screen("Overview") },
    { path: "/restore", title: m("backups.nav.restore"), screen: screen("Browser") },
    { path: "/restores", title: m("backups.nav.restore"), screen: screen("Restores") },
    { path: "/policies", title: m("backups.name"), screen: screen("Policies") },
    { path: "/policies/new", title: m("backups.command.policy"), screen: screen("NewPolicy") },
    { path: "/policies/$id", title: m("backups.name"), screen: screen("Policy") },
    { path: "/policies/$id/edit", title: m("backups.name"), screen: screen("EditPolicy") },
    { path: "/destinations", title: m("backups.name"), screen: screen("Destinations") },
    {
      path: "/destinations/new",
      title: m("backups.command.destination"),
      screen: screen("NewDestination"),
    },
    { path: "/destinations/$id", title: m("backups.name"), screen: screen("Destination") },
    { path: "/tests", title: m("backups.name"), screen: screen("Tests") },
    { path: "/key", title: m("backups.command.key"), screen: screen("Key") },
    { path: "/archives", title: m("backups.command.archive"), screen: screen("Archives") },
    { path: "/server", title: m("backups.name"), screen: screen("ServerRestore") },
  ],
  homeCards: [
    {
      id: "backups",
      title: m("backups.name"),
      card: () => lazy().then((l) => l.card()),
      size: "small",
      order: 30,
      permission: "backups.point.read",
    },
  ],
  rest: () => import("./rest"),
});
