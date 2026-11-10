// The entry is part of what the shell loads before it renders, so it stays
// small: its icons are ones the shell or other modules load already; its
// parts load through lazy.ts, which it names once; its lists are made by
// the small functions below; and it gives the assistant one hint, about
// the module, since the server tells it about each kind.
import {
  AppWindow,
  Gauge,
  Globe,
  House,
  LayoutDashboard,
  type LucideIcon,
  Monitor,
  Network,
  Plus,
  ShieldCheck,
  Zap,
} from "lucide-react";
import { messageIds } from "@/lib/messages";
import { type DetailTab, defineModule, type LazyComponent, type NavEntry } from "../types";
import type messages from "./messages/en.json";

const m = messageIds<typeof messages>();

const lazy = () => import("./lazy");
type Lazy = Awaited<ReturnType<typeof lazy>>;

/** A screen, the settings page or the home card, loaded the first time it shows. */
function page(name: keyof Lazy["pages"]): LazyComponent {
  return () => lazy().then((l): ReturnType<LazyComponent> => l.pages[name]());
}

/** The last part of the ids of the catalog's messages under a prefix. */
type Under<Prefix extends string> = keyof typeof messages extends infer Id
  ? Id extends `${Prefix}.${infer Rest}`
    ? Rest
    : never
  : never;

/** An entry in the icon rail, in the order they are made. */
function nav(id: Under<"home.nav">, icon: LucideIcon, to: string, permission?: string) {
  return { id, label: m(`home.nav.${id}`), icon, to, permission } satisfies Omit<NavEntry, "order">;
}

/** A tab on the detail screens of some kinds. */
function tab(
  id: string,
  kinds: readonly string[],
  title: Under<"home.tab">,
  name: keyof Lazy["tabs"],
  permission?: string,
  order = 1,
): DetailTab {
  return {
    id,
    kinds,
    title: m(`home.tab.${title}`),
    tab: () => lazy().then((l): ReturnType<DetailTab["tab"]> => l.tabs[name]()),
    order,
    permission,
  };
}

export default defineModule({
  id: "home",
  name: m("home.name"),
  description: m("home.description"),
  icon: House,
  nav: [
    // The rail keeps an entry lit while any screen below it shows, so the
    // first one is named for the whole module.
    { id: "overview", label: m("home.name"), icon: LayoutDashboard, to: "/" },
    nav("ups", Zap, "/ups", "home.ups.read"),
    nav("vpns", ShieldCheck, "/vpns", "home.vpn.read"),
    nav("mesh", Network, "/meshes", "home.mesh.read"),
    nav("wake", Monitor, "/wake-devices", "home.wake_device.read"),
    nav("dns", Globe, "/dynamic-dns", "home.dynamic_dns.read"),
    nav("sensors", Gauge, "/sensor-readings", "home.sensors.read"),
    nav("apps", AppWindow, "/sign-in", "home.sso_app.read"),
  ].map((entry, i) => ({ ...entry, order: i + 1 })),
  routes: [
    { path: "/", title: m("home.name"), screen: page("overview") },
    { path: "/sensor-readings", title: m("home.sensors.title"), screen: page("sensors") },
    { path: "/sign-in", title: m("home.nav.apps"), screen: page("signIn") },
    // Where someone confirms it's them before an app that asked signs them in.
    { path: "/sign-in/confirm", title: m("home.nav.apps"), screen: page("confirm") },
  ],
  settings: [
    {
      id: "sensors",
      title: m("home.sensors.title"),
      description: m("home.settings.sensorsHelp"),
      page: page("sensorSettings"),
      permission: "home.sensors.read",
    },
  ],
  homeCards: [
    {
      id: "summary",
      title: m("home.home.title"),
      card: page("card"),
      size: "small",
      order: 40,
      permission: "home.ups.read",
    },
  ],
  commands: [
    {
      id: "add-peer",
      label: m("home.command.addPeer"),
      icon: Plus,
      keywords: ["wireguard", "vpn", "phone", "laptop", "qr"],
      permission: "home.vpn_peer.create",
      run: ({ navigate }) => navigate("/home/vpns"),
    },
    {
      id: "wake",
      label: m("home.command.wake"),
      icon: Monitor,
      keywords: ["wake-on-lan", "wol", "magic packet", "turn on"],
      permission: "home.wake_device.wake",
      run: ({ navigate }) => navigate("/home"),
    },
  ],
  tabs: [
    tab("ups-readings", ["home.ups"], "readings", "ups"),
    tab("vpn-peers", ["home.vpn"], "peers", "vpnPeers", "home.vpn_peer.read"),
    tab("peer-config", ["home.vpn_peer"], "config", "peer"),
    tab("mesh-devices", ["home.mesh"], "devices", "meshDevices"),
    tab("mesh-keys", ["home.mesh_user"], "keys", "meshKeys"),
    tab("name-address", ["home.dynamic_dns"], "address", "address"),
    tab("sensor-readings", ["home.sensors"], "readings", "sensors"),
    tab(
      "app-access",
      ["home.sso_app", "home.oidc_client"],
      "access",
      "access",
      "core.user.read",
      2,
    ),
    tab("client-setup", ["home.oidc_client"], "setup", "oidcSetup"),
  ],
  inbox: [
    {
      codes: ["sensor_alert"],
      actions: () => [
        {
          id: "open-sensors",
          label: m("home.inbox.openSensors"),
          run: ({ navigate }) => navigate("/home/sensor-readings"),
        },
      ],
    },
  ],
  assistantHints: [
    {
      id: "module",
      description: m("home.description"),
      examples: [m("home.hint.vpn"), m("home.hint.ups"), m("home.hint.wake")],
    },
  ],
});
