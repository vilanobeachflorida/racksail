import type { LazyComponent, ResourceContext } from "../types";

// The module's screens, its settings page, its home card and its tabs load
// through this small file. What the shell loads before it renders then
// names only this file, while the list of files each part needs is here,
// loaded the first time one of them opens.

/** The screens, the settings page and the home card. */
export const pages = {
  overview: () => import("./overview"),
  sensors: () => import("./sensors"),
  signIn: () => import("./sign-in"),
  confirm: () => import("./confirm"),
  sensorSettings: () => import("./sensor-settings"),
  card: () => import("./home-card"),
} satisfies Record<string, LazyComponent>;

/** The tabs on the detail screens of the module's kinds. */
export const tabs = {
  ups: () => import("./ups"),
  vpnPeers: () => import("./vpn-peers"),
  peer: () => import("./peer"),
  meshDevices: () => import("./mesh-devices"),
  meshKeys: () => import("./mesh-keys"),
  address: () => import("./address"),
  sensors: () => import("./sensors").then((mod) => ({ default: mod.SensorsTab })),
  access: () => import("./access"),
  oidcSetup: () => import("./oidc-setup"),
} satisfies Record<string, LazyComponent<ResourceContext>>;
