// The entry is part of what the shell loads before it renders, so it holds
// only what the first screen shows of the module and stays small: its icons
// but the app sign-in's are ones the shell or other modules load already;
// its screens and home card load through lazy.ts, which it names once; and
// its rail is made by the small function below. Everything else is in
// rest.ts.
import {
  AppWindow,
  Gauge,
  Globe,
  LayoutDashboard,
  type LucideIcon,
  Monitor,
  Network,
  ShieldCheck,
  Zap,
} from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineModule, type LazyComponent, type NavEntry } from "../types";
import type messages from "./messages/en.json";

const m = messageIds<typeof messages>();

const lazy = () => import("./lazy");
type Lazy = Awaited<ReturnType<typeof lazy>>;

/** A screen or the home card, loaded the first time it shows. */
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

export default defineModule({
  id: "home",
  name: m("home.name"),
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
  rest: () => import("./rest"),
});
