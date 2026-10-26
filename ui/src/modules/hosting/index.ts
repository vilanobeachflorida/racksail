// Every icon here is part of what the shell loads before it renders, so
// the module uses icons the shell or other modules load already.
import { Gauge, ListChecks, OctagonAlert, Plus, Settings, Store, Users } from "lucide-react";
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
  description: m("hosting.description"),
  icon: Users,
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
  settings: [
    {
      id: "emails",
      title: m("hosting.settings.emails"),
      description: m("hosting.settings.emailsHelp"),
      page: screen("emails"),
      permission: "hosting.email_template.read",
    },
    {
      id: "billing",
      title: m("hosting.settings.billing"),
      description: m("hosting.settings.billingHelp"),
      page: screen("billing"),
      permission: "hosting.billing.read",
    },
  ],
  commands: [
    {
      id: "open-account",
      label: m("hosting.commands.open"),
      icon: Plus,
      keywords: ["provision"],
      permission: "core.account.create",
      run: ({ navigate }) => navigate("/hosting/open"),
    },
    {
      id: "new-plan",
      label: m("hosting.commands.newPlan"),
      icon: Plus,
      keywords: ["package"],
      permission: "hosting.plan.create",
      run: ({ navigate }) => navigate("/hosting/plans/new"),
    },
    {
      id: "usage",
      label: m("hosting.commands.usage"),
      icon: Gauge,
      keywords: ["limits", "bandwidth", "quota"],
      permission: "hosting.customer.read",
      run: ({ navigate }) => navigate("/hosting/usage"),
    },
    {
      id: "suspensions",
      label: m("hosting.commands.suspensions"),
      icon: OctagonAlert,
      keywords: ["suspended", "terminated"],
      permission: "hosting.customer.read",
      run: ({ navigate }) => navigate("/hosting/suspensions"),
    },
  ],
  tabs: [
    {
      id: "account",
      kinds: ["core.account"],
      title: m("hosting.tab.title"),
      tab: async () => ({ default: await (await loaders()).accountTab() }),
      order: 10,
      permission: "hosting.customer.read",
    },
  ],
  inbox: [
    {
      codes: ["over_limit"],
      actions: () => [
        {
          id: "usage",
          label: m("hosting.inbox.actions.usage"),
          icon: Gauge,
          run: ({ navigate }) => navigate("/hosting/usage"),
        },
      ],
    },
    {
      codes: ["removing"],
      actions: () => [
        {
          id: "suspensions",
          label: m("hosting.inbox.actions.suspensions"),
          icon: OctagonAlert,
          run: ({ navigate }) => navigate("/hosting/suspensions"),
        },
      ],
    },
    {
      codes: ["billing_failing"],
      actions: () => [
        {
          id: "billing",
          label: m("hosting.inbox.actions.billing"),
          icon: Settings,
          permission: "hosting.billing.read",
          run: ({ navigate }) => navigate("/settings/hosting/billing"),
        },
      ],
    },
  ],
  // Its screens are its kinds' own, so its hints are about the module.
  assistantHints: [
    {
      id: "business",
      description: m("hosting.hints.business"),
      examples: [m("hosting.hints.businessClose"), m("hosting.hints.planExample")],
      permission: "hosting.customer.read",
    },
  ],
});
