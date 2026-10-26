import {
  AppWindow,
  BatteryCharging,
  Globe,
  House,
  KeyRound,
  LayoutDashboard,
  Network,
  Power,
  Shield,
  Thermometer,
  UserPlus,
} from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineModule } from "../types";
import { kindNames, paths } from "./links";
import type messages from "./messages/en.json";

const m = messageIds<typeof messages>();

export default defineModule({
  id: "home",
  name: m("home.name"),
  description: m("home.description"),
  icon: House,
  nav: [
    { id: "overview", label: m("home.nav.overview"), icon: LayoutDashboard, to: "/", order: 1 },
    {
      id: "ups",
      label: m("home.nav.ups"),
      icon: BatteryCharging,
      to: "/ups",
      order: 2,
      permission: "home.ups.read",
    },
    {
      id: "vpns",
      label: m("home.nav.vpns"),
      icon: Shield,
      to: "/vpns",
      order: 3,
      permission: "home.vpn.read",
    },
    {
      id: "mesh",
      label: m("home.nav.mesh"),
      icon: Network,
      to: "/meshes",
      order: 4,
      permission: "home.mesh.read",
    },
    {
      id: "wake",
      label: m("home.nav.wake"),
      icon: Power,
      to: "/wake-devices",
      order: 5,
      permission: "home.wake_device.read",
    },
    {
      id: "dns",
      label: m("home.nav.dns"),
      icon: Globe,
      to: "/dynamic-dns",
      order: 6,
      permission: "home.dynamic_dns.read",
    },
    {
      id: "sensors",
      label: m("home.nav.sensors"),
      icon: Thermometer,
      to: "/sensor-readings",
      order: 7,
      permission: "home.sensors.read",
    },
    {
      id: "apps",
      label: m("home.nav.apps"),
      icon: AppWindow,
      to: "/sso-apps",
      order: 8,
      permission: "home.sso_app.read",
    },
  ],
  routes: [
    { path: "/", title: m("home.overview.title"), screen: () => import("./overview") },
    { path: "/sensor-readings", title: m("home.sensors.title"), screen: () => import("./sensors") },
  ],
  homeCards: [
    {
      id: "summary",
      title: m("home.home.title"),
      card: () => import("./home-card"),
      size: "small",
      order: 40,
      permission: "home.ups.read",
    },
  ],
  commands: [
    {
      id: "add-peer",
      label: m("home.command.addPeer"),
      icon: UserPlus,
      keywords: ["wireguard", "vpn", "phone", "laptop", "qr"],
      permission: "home.vpn_peer.create",
      run: ({ navigate }) => navigate(paths.vpns),
    },
    {
      id: "wake",
      label: m("home.command.wake"),
      icon: Power,
      keywords: ["wake-on-lan", "wol", "magic packet", "turn on"],
      permission: "home.wake_device.wake",
      run: ({ navigate }) => navigate(paths.overview),
    },
    {
      id: "sensors",
      label: m("home.command.sensors"),
      icon: Thermometer,
      keywords: ["temperature", "fan", "lm-sensors", "hardware"],
      permission: "home.sensors.read",
      run: ({ navigate }) => navigate(paths.sensorReadings),
    },
    {
      id: "new-ups",
      label: m("home.command.newUps"),
      icon: BatteryCharging,
      keywords: ["nut", "power", "battery", "shutdown"],
      permission: "home.ups.create",
      run: ({ navigate }) => navigate(`${paths.ups}/new`),
    },
    {
      id: "new-name",
      label: m("home.command.newName"),
      icon: Globe,
      keywords: ["ddns", "dynamic dns", "public address", "ip"],
      permission: "home.dynamic_dns.create",
      run: ({ navigate }) => navigate(`${paths.dns}/new`),
    },
    {
      id: "new-app",
      label: m("home.command.newApp"),
      icon: AppWindow,
      keywords: ["sso", "single sign-on", "forward auth", "login"],
      permission: "home.sso_app.create",
      run: ({ navigate }) => navigate(`${paths.apps}/new`),
    },
    {
      id: "new-client",
      label: m("home.command.newClient"),
      icon: KeyRound,
      keywords: ["oidc", "openid connect", "oauth", "sso"],
      permission: "home.oidc_client.create",
      run: ({ navigate }) => navigate(`${paths.clients}/new`),
    },
  ],
  tabs: [
    {
      id: "ups-readings",
      kinds: [kindNames.ups],
      title: m("home.tab.readings"),
      tab: () => import("./ups"),
      order: 1,
    },
    {
      id: "vpn-peers",
      kinds: [kindNames.vpn],
      title: m("home.tab.peers"),
      tab: () => import("./vpn-peers"),
      order: 1,
      permission: "home.vpn_peer.read",
    },
    {
      id: "peer-config",
      kinds: [kindNames.peer],
      title: m("home.tab.config"),
      tab: () => import("./peer"),
      order: 1,
    },
    {
      id: "mesh-devices",
      kinds: [kindNames.mesh],
      title: m("home.tab.devices"),
      tab: () => import("./mesh-devices"),
      order: 1,
    },
    {
      id: "mesh-keys",
      kinds: [kindNames.meshUser],
      title: m("home.tab.keys"),
      tab: () => import("./mesh-keys"),
      order: 1,
    },
    {
      id: "name-address",
      kinds: [kindNames.dns],
      title: m("home.tab.address"),
      tab: () => import("./address"),
      order: 1,
    },
    {
      id: "sensor-readings",
      kinds: [kindNames.sensors],
      title: m("home.tab.readings"),
      tab: () => import("./sensors").then((mod) => ({ default: mod.SensorsTab })),
      order: 1,
    },
    {
      id: "app-access",
      kinds: [kindNames.app, kindNames.client],
      title: m("home.tab.access"),
      tab: () => import("./access"),
      order: 2,
      permission: "core.user.read",
    },
    {
      id: "client-setup",
      kinds: [kindNames.client],
      title: m("home.tab.setup"),
      tab: () => import("./oidc-setup"),
      order: 1,
    },
  ],
  resourceCommands: [
    {
      id: "add-peer",
      kinds: [kindNames.vpn],
      label: m("home.command.addPeerTo"),
      icon: UserPlus,
      keywords: ["wireguard", "phone", "qr"],
      permission: "home.vpn_peer.create",
      run: ({ navigate, resource }) => navigate(paths.vpn(resource.id)),
    },
    {
      id: "rekey",
      kinds: [kindNames.peer],
      label: m("home.command.rekey"),
      icon: KeyRound,
      keywords: ["lost", "keys", "qr"],
      permission: "home.vpn_peer.keys",
      run: ({ navigate, resource }) => navigate(paths.peer(resource.id)),
    },
    {
      id: "mesh-key",
      kinds: [kindNames.meshUser],
      label: m("home.command.meshKey"),
      icon: KeyRound,
      keywords: ["pre-auth", "tailscale", "join"],
      permission: "home.mesh_user.keys",
      run: ({ navigate, resource }) => navigate(paths.meshUser(resource.id)),
    },
  ],
  inbox: [
    {
      codes: ["on_battery", "replace_battery"],
      actions: (item) =>
        item.subject
          ? [
              {
                id: "open-ups",
                label: m("home.inbox.openUps"),
                run: ({ navigate }) => navigate(paths.upsOne(item.subject ?? "")),
              },
            ]
          : [],
    },
    {
      codes: ["sensor_alert"],
      actions: () => [
        {
          id: "open-sensors",
          label: m("home.inbox.openSensors"),
          run: ({ navigate }) => navigate(paths.sensorReadings),
        },
      ],
    },
    {
      codes: ["carrier_nat", "name_stale"],
      actions: (item) =>
        item.subject
          ? [
              {
                id: "open-name",
                label: m("home.inbox.openName"),
                run: ({ navigate }) => navigate(paths.name(item.subject ?? "")),
              },
            ]
          : [],
    },
  ],
  assistantHints: [
    {
      id: "module",
      description: m("home.hint.module"),
      examples: [m("home.hint.module.example1"), m("home.hint.module.example2")],
    },
    {
      id: "ups",
      kind: kindNames.ups,
      description: m("home.hint.ups"),
      examples: [m("home.hint.ups.example1"), m("home.hint.ups.example2")],
    },
    {
      id: "vpn",
      kind: kindNames.vpn,
      description: m("home.hint.vpn"),
      examples: [m("home.hint.vpn.example1"), m("home.hint.vpn.example2")],
    },
    {
      id: "mesh",
      kind: kindNames.mesh,
      description: m("home.hint.mesh"),
      examples: [m("home.hint.mesh.example1")],
    },
    {
      id: "wake",
      kind: kindNames.wake,
      action: "wake",
      description: m("home.hint.wake"),
      examples: [m("home.hint.wake.example1")],
      permission: "home.wake_device.wake",
    },
    {
      id: "dns",
      kind: kindNames.dns,
      description: m("home.hint.dns"),
      examples: [m("home.hint.dns.example1"), m("home.hint.dns.example2")],
    },
    {
      id: "sensors",
      kind: kindNames.sensors,
      description: m("home.hint.sensors"),
      examples: [m("home.hint.sensors.example1")],
    },
    {
      id: "app",
      kind: kindNames.app,
      description: m("home.hint.app"),
      examples: [m("home.hint.app.example1")],
    },
    {
      id: "client",
      kind: kindNames.client,
      description: m("home.hint.client"),
      examples: [m("home.hint.client.example1")],
    },
  ],
});
