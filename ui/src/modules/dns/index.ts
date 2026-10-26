import { Plus, ShieldCheck, Signpost } from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineModule, type ResourceCommandContext } from "../types";
import type messages from "./messages/en.json";

// Only the entry catalog's ids: the shell shows these before any of the
// module's screens, and their words, have loaded.
const m = messageIds<typeof messages>();

const zones = () => import("./screens/zones");
const zone = () => import("./screens/zone");
const importScreen = () => zone().then((s) => ({ default: s.ImportScreen }));

// The commands that open a zone at one of its tabs: the tab, the label
// and the permission it needs.
const zoneTabs = [
  ["records", "dns.command.records", "dns.record.read"],
  ["templates", "dns.command.template", "dns.record.create"],
  ["dnssec", "dns.command.dnssec", "dns.zone.read"],
  ["nameservers", "dns.command.nameservers", "dns.zone.read"],
  ["propagation", "dns.command.propagation", "dns.zone.read"],
  ["import", "dns.command.importRecords", "dns.record.create"],
] as const;

/** Opens a zone's screen at one of its tabs. */
const openZone =
  (tab: string) =>
  ({ navigate, resource }: ResourceCommandContext) =>
    navigate(`/dns/zones/${resource.id}/${tab}`);

export default defineModule({
  id: "dns",
  name: m("dns.name"),
  description: m("dns.description"),
  icon: Signpost,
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
  settings: [
    {
      id: "server",
      title: m("dns.name"),
      description: m("dns.settingsPage.description"),
      page: () => zones().then((s) => ({ default: s.DnsSettingsPage })),
      permission: "dns.settings.read",
    },
  ],
  commands: [
    {
      id: "new-zone",
      label: m("dns.command.newZone"),
      icon: Plus,
      permission: "dns.zone.create",
      run: ({ navigate }) => navigate("/dns/zones/new"),
    },
    {
      id: "import-zone",
      label: m("dns.command.import"),
      permission: "dns.zone.create",
      run: ({ navigate }) => navigate("/dns/import"),
    },
    {
      // Only the server's administrators add reverse zones, which a
      // permission can't tell; the screen says so to anyone else.
      id: "reverse-zone",
      label: m("dns.command.reverse"),
      permission: "dns.zone.create",
      run: ({ navigate }) => navigate("/dns/zones/reverse"),
    },
  ],
  tabs: [
    {
      id: "account-zones",
      kinds: ["core.account"],
      title: m("dns.route.zones"),
      tab: () => zones().then((s) => ({ default: s.AccountZonesTab })),
      order: 40,
      permission: "dns.zone.read",
    },
  ],
  inbox: [
    {
      codes: ["ds_waiting"],
      actions: (item) =>
        item.subject
          ? [
              {
                id: "show-ds",
                label: m("dns.inbox.showDS"),
                icon: ShieldCheck,
                permission: "dns.zone.read",
                run: ({ navigate }) => navigate(`/dns/zones/${item.subject}/dnssec`),
              },
            ]
          : [],
    },
  ],
  resourceCommands: [
    ...zoneTabs.map(([tab, label, permission]) => ({
      id: tab,
      kinds: ["dns.zone"],
      label: m(label),
      permission,
      run: openZone(tab),
    })),
  ],
  assistantHints: [
    {
      id: "zones",
      kind: "dns.zone",
      description: m("dns.hint.zone"),
      examples: [m("dns.hint.zoneExample1")],
      permission: "dns.zone.read",
    },
    {
      id: "records",
      kind: "dns.record",
      description: m("dns.hint.record"),
      examples: [m("dns.hint.recordExample1")],
      permission: "dns.record.read",
    },
  ],
});
