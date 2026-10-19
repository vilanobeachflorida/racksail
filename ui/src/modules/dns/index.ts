import { FileInput, Globe, Plus, Radar, ShieldCheck, Signpost } from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineModule, type ResourceCommandContext } from "../types";
import type messages from "./messages/en.json";

// Only the entry catalog's ids: the shell shows these before any of the
// module's screens, and their words, have loaded.
const m = messageIds<typeof messages>();

const zones = () => import("./screens/zones");
const zone = () => import("./screens/zone");
const importScreen = () => import("./screens/import");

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
      label: m("dns.nav.zones"),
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
      title: m("dns.route.newZone"),
      screen: () => zones().then((s) => ({ default: s.NewZoneScreen })),
    },
    {
      path: "/zones/reverse",
      title: m("dns.route.reverseZone"),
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
    { path: "/zones/$zoneId/import", title: m("dns.route.import"), screen: importScreen },
    { path: "/import", title: m("dns.route.import"), screen: importScreen },
  ],
  homeCards: [
    {
      id: "zones",
      title: m("dns.card.title"),
      card: () => import("./cards/zones"),
      order: 40,
      permission: "dns.zone.read",
    },
  ],
  settings: [
    {
      id: "server",
      title: m("dns.settingsPage.title"),
      description: m("dns.settingsPage.description"),
      page: () => import("./settings/dns"),
      permission: "dns.settings.read",
    },
  ],
  commands: [
    {
      id: "new-zone",
      label: m("dns.command.newZone"),
      icon: Plus,
      keywords: ["dns", "domain", "zone", "add"],
      permission: "dns.zone.create",
      run: ({ navigate }) => navigate("/dns/zones/new"),
    },
    {
      id: "import-zone",
      label: m("dns.command.import"),
      icon: FileInput,
      keywords: ["dns", "zone file", "axfr", "transfer", "migrate"],
      permission: "dns.zone.create",
      run: ({ navigate }) => navigate("/dns/import"),
    },
    {
      id: "reverse-zone",
      label: m("dns.command.reverse"),
      icon: Globe,
      keywords: ["dns", "ptr", "reverse", "in-addr.arpa", "ip6.arpa"],
      permission: "dns.zone.create",
      run: ({ navigate }) => navigate("/dns/zones/reverse"),
    },
  ],
  tabs: [
    {
      id: "account-zones",
      kinds: ["core.account"],
      title: m("dns.tab.accountZones"),
      tab: () => import("./tabs/account-zones"),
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
    {
      id: "records",
      kinds: ["dns.zone"],
      label: m("dns.command.records"),
      keywords: ["dns", "records", "edit"],
      permission: "dns.record.read",
      run: openZone("records"),
    },
    {
      id: "template",
      kinds: ["dns.zone"],
      label: m("dns.command.template"),
      keywords: ["dns", "mail", "google", "microsoft", "fastmail", "proton", "zoho", "icloud"],
      permission: "dns.record.create",
      run: openZone("templates"),
    },
    {
      id: "dnssec",
      kinds: ["dns.zone"],
      label: m("dns.command.dnssec"),
      icon: ShieldCheck,
      keywords: ["dnssec", "ds", "registrar", "keys"],
      permission: "dns.zone.read",
      run: openZone("dnssec"),
    },
    {
      id: "nameservers",
      kinds: ["dns.zone"],
      label: m("dns.command.nameservers"),
      keywords: ["nameservers", "glue", "registrar", "delegation"],
      permission: "dns.zone.read",
      run: openZone("nameservers"),
    },
    {
      id: "propagation",
      kinds: ["dns.zone"],
      label: m("dns.command.propagation"),
      icon: Radar,
      keywords: ["propagation", "resolvers", "check"],
      permission: "dns.zone.read",
      run: openZone("propagation"),
    },
    {
      id: "import-records",
      kinds: ["dns.zone"],
      label: m("dns.command.importRecords"),
      icon: FileInput,
      keywords: ["import", "zone file", "axfr"],
      permission: "dns.record.create",
      run: openZone("import"),
    },
    {
      id: "zone-of-record",
      kinds: ["dns.record"],
      label: m("dns.command.recordZone"),
      keywords: ["zone", "records"],
      permission: "dns.zone.read",
      run: ({ navigate, resource }) => {
        const spec = resource.spec as { zone?: string } | undefined;
        navigate(spec?.zone ? `/dns/zones/${spec.zone}` : "/dns/zones");
      },
    },
  ],
  assistantHints: [
    {
      id: "zones",
      kind: "dns.zone",
      description: m("dns.hint.zone"),
      examples: [
        m("dns.hint.zoneExample1"),
        m("dns.hint.zoneExample2"),
        m("dns.hint.zoneExample3"),
      ],
      permission: "dns.zone.read",
    },
    {
      id: "records",
      kind: "dns.record",
      description: m("dns.hint.record"),
      examples: [m("dns.hint.recordExample1"), m("dns.hint.recordExample2")],
      permission: "dns.record.read",
    },
    {
      id: "rollover",
      kind: "dns.zone",
      action: "roll_ksk",
      description: m("dns.hint.rollover"),
      examples: [m("dns.hint.rolloverExample")],
      permission: "dns.zone.roll_ksk",
    },
    {
      id: "delegation",
      kind: "dns.zone",
      description: m("dns.hint.delegation"),
      examples: [m("dns.hint.delegationExample1"), m("dns.hint.delegationExample2")],
      permission: "dns.zone.read",
    },
    {
      id: "templates",
      kind: "dns.zone",
      description: m("dns.hint.templates"),
      examples: [m("dns.hint.templatesExample")],
      permission: "dns.record.create",
    },
  ],
});
