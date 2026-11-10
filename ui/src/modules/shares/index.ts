import { FolderTree, Users } from "lucide-react";
import { defineModule } from "../types";
import { kindNames } from "./links";
import { m } from "./messages";

export default defineModule({
  id: "shares",
  name: m("shares.name"),
  nav: [
    {
      id: "shares",
      label: m("shares.nav.shares"),
      icon: FolderTree,
      to: "/",
      order: 10,
      permission: `${kindNames.share}.read`,
    },
    {
      id: "users",
      label: m("shares.nav.users"),
      icon: Users,
      to: "/users",
      order: 20,
      permission: `${kindNames.user}.read`,
    },
  ],
  routes: [
    { path: "/", title: m("shares.title.shares"), screen: () => import("./screens/shares") },
    { path: "/shares", title: m("shares.title.shares"), screen: () => import("./screens/shares") },
    {
      path: "/shares/new",
      title: m("shares.title.new"),
      screen: () => import("./screens/share-form"),
    },
    {
      path: "/shares/$shareId",
      title: m("shares.title.share"),
      screen: () => import("./screens/share"),
    },
    {
      path: "/shares/$shareId/edit",
      title: m("shares.title.edit"),
      screen: () => import("./screens/share-form"),
    },
    { path: "/users", title: m("shares.title.users"), screen: () => import("./screens/users") },
  ],
  homeCards: [
    {
      id: "shares",
      title: m("shares.card.title"),
      card: () => import("./screens/card"),
      size: "small",
      order: 40,
      permission: `${kindNames.share}.read`,
    },
  ],
  rest: () => import("./rest"),
});
