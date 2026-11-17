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
  // Scans and integrity monitoring's settings are the panel's own screens
  // of the module's kinds, at /security/scans and /security/integrity.
  routes: [
    { path: "/", title: m("security.name"), screen: screen("Overview") },
    { path: "/findings", title: m("security.route.findings"), screen: screen("Findings") },
    { path: "/quarantine", title: m("security.route.quarantine"), screen: screen("Quarantine") },
    { path: "/changes", title: m("security.route.integrity"), screen: screen("Integrity") },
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
