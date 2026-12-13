// Every icon here is part of what the shell loads before it renders, so
// the module uses icons the shell or other modules load already, but for
// notices' megaphone: mail's envelope, the one at hand, would make them
// look like the Mail module's entry.
import { ListChecks, Megaphone, Store, Users } from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineModule } from "../types";
import type messages from "./messages/en.json";

const m = messageIds<typeof messages>();

type Screens = typeof import("./parts").screens;

/** Loads what loads the module's parts, from one place so the entry names it once. */
const loaders = () => import("./loaders");

/** Loads one of the module's screens or settings pages, which load together. */
function screen<K extends keyof Screens>(name: K): () => Promise<{ default: Screens[K] }> {
  return async () => ({ default: (await (await loaders()).parts()).screens[name] });
}

export default defineModule({
  id: "hosting",
  name: m("hosting.name"),
  nav: [
    {
      id: "customers",
      label: m("hosting.nav.customers"),
      icon: Users,
      to: "/customers",
      order: 0,
      permission: "hosting.customer.read",
    },
    {
      id: "plans",
      label: m("hosting.nav.plans"),
      icon: ListChecks,
      to: "/plans",
      order: 1,
      permission: "hosting.plan.read",
    },
    {
      id: "resellers",
      label: m("hosting.nav.resellers"),
      icon: Store,
      to: "/resellers",
      order: 2,
      permission: "hosting.reseller.read",
    },
    // Notices to customers, which the kind's own screens list, write and send.
    {
      id: "notices",
      label: m("hosting.nav.notices"),
      icon: Megaphone,
      to: "/notices",
      order: 3,
      permission: "hosting.notice.read",
    },
  ],
  // Each route's path, the section its title names and the screen it
  // shows; screens of one thing name it themselves.
  routes: (
    [
      ["/", "customers", "customers"],
      ["/customers", "customers", "customers"],
      ["/open", "customers", "open"],
      // The shell's own "New customer" comes here, ahead of the screen of one.
      ["/customers/new", "customers", "open"],
      ["/customers/$customerId", "customers", "customer"],
      ["/customers/$customerId/edit", "customers", "customerEdit"],
      ["/usage", "customers", "usage"],
      ["/suspensions", "customers", "suspensions"],
      ["/plans", "plans", "plans"],
      ["/plans/new", "plans", "plan"],
      ["/plans/$planId", "plans", "plan"],
      ["/resellers", "resellers", "resellers"],
      ["/resellers/new", "resellers", "resellerEdit"],
      ["/resellers/$resellerId", "resellers", "reseller"],
      ["/resellers/$resellerId/edit", "resellers", "resellerEdit"],
    ] as const
  ).map(([path, title, name]) => ({
    path,
    title: m(`hosting.nav.${title}`),
    screen: screen(name),
  })),
  homeCards: [
    {
      id: "business",
      title: m("hosting.cards.title"),
      card: async () => ({ default: await (await loaders()).businessCard() }),
      size: "small",
      order: 20,
      permission: "hosting.customer.read",
    },
  ],
  rest: () => import("./rest"),
});
