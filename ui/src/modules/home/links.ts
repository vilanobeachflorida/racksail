/*
 * Where the module's kinds and screens are, for its screens and its home
 * card. The entry and the rest, which load with the shell, write the few
 * they need themselves, so none of this loads before the module's screens
 * do.
 */

/** The module's kinds, by what they are. */
export const kindNames = {
  ups: "home.ups",
  vpn: "home.vpn",
  peer: "home.vpn_peer",
  mesh: "home.mesh",
  meshUser: "home.mesh_user",
  wake: "home.wake_device",
  dns: "home.dynamic_dns",
  sensors: "home.sensors",
  app: "home.sso_app",
  client: "home.oidc_client",
} as const;

const one = (base: string) => (id: string) => `${base}/${encodeURIComponent(id)}`;

/** Where the module's screens are, its own and the generic screens of its kinds. */
export const paths = {
  overview: "/home",
  sensorReadings: "/home/sensor-readings",
  signIn: "/home/sign-in",
  sensorSettings: "/settings/home/sensors",
  ups: "/home/ups",
  vpns: "/home/vpns",
  peers: "/home/vpn-peers",
  meshes: "/home/meshes",
  meshUsers: "/home/mesh-users",
  wake: "/home/wake-devices",
  dns: "/home/dynamic-dns",
  sensors: "/home/sensors",
  apps: "/home/sso-apps",
  clients: "/home/oidc-clients",
  upsOne: one("/home/ups"),
  vpn: one("/home/vpns"),
  peer: one("/home/vpn-peers"),
  mesh: one("/home/meshes"),
  meshUser: one("/home/mesh-users"),
  wakeOne: one("/home/wake-devices"),
  name: one("/home/dynamic-dns"),
  sensorsOne: one("/home/sensors"),
  app: one("/home/sso-apps"),
  client: one("/home/oidc-clients"),
} as const;
