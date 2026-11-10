import { Signpost } from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineModule } from "../types";
import type messages from "./messages/en.json";

// Only the entry catalog's ids: the shell shows these before any of the
// module's screens, and their words, have loaded.
const m = messageIds<typeof messages>();

const zones = () => import("./screens/zones");
const zone = () => import("./screens/zone");
const importScreen = () => zone().then((s) => ({ default: s.ImportScreen }));

export default defineModule({
  id: "dns",
  name: m("dns.name"),
  nav: [
    {
      id: "zones",
      label: m("dns.name"),
      icon: Signpost,
      to: "/",
      order: 40,
      permission: "dns.zone.read",
    },
  ],
  routes: [
    { path: "/", title: m("dns.route.zones"), screen: zones },
    { path: "/zones", title: m("dns.route.zones"), screen: zones },
    {
      path: "/zones/new",
      title: m("dns.command.newZone"),
      screen: () => zones().then((s) => ({ default: s.NewZoneScreen })),
    },
    {
      path: "/zones/reverse",
      title: m("dns.command.reverse"),
      screen: () => zones().then((s) => ({ default: s.ReverseZoneScreen })),
    },
    // One route for a zone and each of its tabs, so moving between tabs
    // keeps what the record editor holds.
    { path: "/zones/$zoneId/{-$tab}", title: m("dns.route.zone"), screen: zone },
    {
      path: "/zones/$zoneId/edit",
      title: m("dns.route.zone"),
      screen: () => zone().then((s) => ({ default: s.ZoneEditScreen })),
    },
    { path: "/zones/$zoneId/import", title: m("dns.command.import"), screen: importScreen },
    { path: "/import", title: m("dns.command.import"), screen: importScreen },
  ],
  homeCards: [
    {
      id: "zones",
      title: m("dns.name"),
      card: () => import("./cards/zones"),
      order: 40,
      permission: "dns.zone.read",
    },
  ],
  rest: () => import("./rest"),
});
