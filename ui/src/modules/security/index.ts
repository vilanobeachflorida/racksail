import { ShieldCheck } from "lucide-react";
import { defineModule } from "../types";
import { m } from "./ids";

type Routes = typeof import("./routes");

const lazy = () => import("./lazy");

const screen = (name: keyof Routes) => () =>
  lazy()
    .then((l) => l.routes())
    .then((routes) => ({ default: routes[name] }));

export default defineModule({
  id: "security",
  name: m("security.name"),
  nav: [
    {
      id: "overview",
      label: m("security.name"),
      icon: ShieldCheck,
      to: "/",
      order: 1,
      permission: "security.finding.read",
    },
  ],
  // A scan's own page and integrity monitoring's settings are the panel's
  // screens of the module's kinds.
  routes: [
    { path: "/", title: m("security.name"), screen: screen("Overview") },
    { path: "/findings", title: m("security.route.findings"), screen: screen("Findings") },
    { path: "/quarantine", title: m("security.route.quarantine"), screen: screen("Quarantine") },
    { path: "/changes", title: m("security.route.integrity"), screen: screen("Integrity") },
    { path: "/scans", title: m("security.route.scans"), screen: screen("Scans") },
    { path: "/scans/new", title: m("security.route.newScan"), screen: screen("NewScan") },
    {
      path: "/scans/$scanId/edit",
      title: m("security.route.editScan"),
      screen: screen("EditScan"),
    },
  ],
  homeCards: [
    {
      id: "security",
      title: m("security.name"),
      card: () => lazy().then((l) => l.card()),
      size: "small",
      order: 35,
      permission: "security.finding.read",
    },
  ],
  rest: () => import("./rest"),
});
