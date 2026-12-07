import { House, Monitor, Plus } from "lucide-react";
import { messageIds } from "@/lib/messages";
import { type DetailTab, defineRest, type LazyComponent, type ResourceContext } from "../types";
import type entry from "./messages/en.json";
import type messages from "./messages/rest/en.json";

const m = messageIds<typeof entry & typeof messages>();

/** The last part of the ids of the rest's messages under a prefix. */
type Under<Prefix extends string> = keyof typeof messages extends infer Id
  ? Id extends `${Prefix}.${infer Rest}`
    ? Rest
    : never
  : never;

/** A tab on the detail screens of some kinds. */
function tab(
  id: string,
  kinds: readonly string[],
  title: Under<"home.tab">,
  load: LazyComponent<ResourceContext>,
  permission?: string,
  order = 1,
): DetailTab {
  return { id, kinds, title: m(`home.tab.${title}`), tab: load, order, permission };
}

export default defineRest({
  description: m("home.description"),
  icon: House,
  settings: [
    {
      id: "sensors",
      title: m("home.sensors.title"),
      description: m("home.settings.sensorsHelp"),
      page: () => import("./sensor-settings"),
      permission: "home.sensors.read",
    },
  ],
  commands: [
    {
      id: "add-peer",
      label: m("home.command.addPeer"),
      icon: Plus,
      keywords: ["wireguard", "vpn", "phone", "laptop", "qr"],
      permission: "home.vpn_peer.create",
      start: true,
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
    tab("ups-readings", ["home.ups"], "readings", () => import("./ups")),
    tab("vpn-peers", ["home.vpn"], "peers", () => import("./vpn-peers"), "home.vpn_peer.read"),
    tab("peer-config", ["home.vpn_peer"], "config", () => import("./peer")),
    tab("mesh-devices", ["home.mesh"], "devices", () => import("./mesh-devices")),
    tab("mesh-keys", ["home.mesh_user"], "keys", () => import("./mesh-keys")),
    tab("name-address", ["home.dynamic_dns"], "address", () => import("./address")),
    tab("sensor-readings", ["home.sensors"], "readings", () =>
      import("./sensors").then((mod) => ({ default: mod.SensorsTab })),
    ),
    tab(
      "app-access",
      ["home.sso_app", "home.oidc_client"],
      "access",
      () => import("./access"),
      "core.user.read",
      2,
    ),
    tab("client-setup", ["home.oidc_client"], "setup", () => import("./oidc-setup")),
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
  // One hint, about the module, since the server tells the assistant about
  // each kind.
  assistantHints: [
    {
      id: "module",
      description: m("home.description"),
      examples: [m("home.hint.vpn"), m("home.hint.ups"), m("home.hint.wake")],
    },
  ],
});
