import { Database, FolderOpen, Gauge, HardDrive, Zap } from "lucide-react";
import { defineModule } from "../types";
import { m } from "./ids";

type Routes = typeof import("./routes");

const lazy = () => import("./lazy");

const screen = (name: keyof Routes) => () =>
  lazy()
    .then((l) => l.routes())
    .then((routes) => ({ default: routes[name] }));

export default defineModule({
  id: "storage",
  name: m("storage.name"),
  nav: [
    // The rail keeps an entry lit while any screen below it shows, so the
    // first one is named for the whole module.
    { id: "overview", label: m("storage.name"), icon: Gauge, to: "/", order: 1 },
    {
      id: "disks",
      label: m("storage.nav.disks"),
      icon: HardDrive,
      to: "/disks",
      order: 2,
      permission: "storage.disk.read",
    },
    {
      id: "pools",
      label: m("storage.nav.pools"),
      icon: Database,
      to: "/pools",
      order: 3,
      permission: "storage.pool.read",
    },
    {
      id: "cache",
      label: m("storage.nav.cache"),
      icon: Zap,
      to: "/cache",
      order: 4,
      permission: "storage.pool.read",
    },
    {
      id: "volumes",
      label: m("storage.nav.volumes"),
      icon: FolderOpen,
      to: "/volumes",
      order: 5,
      permission: "storage.volume.read",
    },
  ],
  // Titles are the rail's and the kinds' words, which the shell has already.
  routes: [
    { path: "/", title: m("storage.name"), screen: screen("Overview") },
    { path: "/disks", title: m("storage.nav.disks"), screen: screen("Disks") },
    { path: "/disks/$diskId", title: m("storage.kinds.disk.title"), screen: screen("Disk") },
    { path: "/pools", title: m("storage.nav.pools"), screen: screen("Pools") },
    { path: "/pools/new", title: m("storage.command.newPool"), screen: screen("NewPool") },
    { path: "/pools/$poolId", title: m("storage.kinds.pool.title"), screen: screen("Pool") },
    { path: "/import", title: m("storage.command.import"), screen: screen("Import") },
    { path: "/cache", title: m("storage.nav.cache"), screen: screen("Cache") },
    { path: "/volumes", title: m("storage.nav.volumes"), screen: screen("Volumes") },
    {
      path: "/volumes/$volumeId",
      title: m("storage.kinds.volume.title"),
      screen: screen("Volume"),
    },
  ],
  homeCards: [
    {
      id: "health",
      title: m("storage.name"),
      card: () => lazy().then((l) => l.card()),
      size: "medium",
      order: 20,
      permission: "storage.pool.read",
    },
  ],
  rest: () => import("./rest"),
});
