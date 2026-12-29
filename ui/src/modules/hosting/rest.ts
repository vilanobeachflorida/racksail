import { Briefcase, Gauge, OctagonAlert, Plus, Settings } from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineRest } from "../types";
import { accountTab, parts } from "./loaders";
import type entry from "./messages/en.json";
import type messages from "./messages/rest/en.json";

const m = messageIds<typeof entry & typeof messages>();

type Screens = Awaited<ReturnType<typeof parts>>["screens"];

/** Loads one of the module's settings pages, which load with its screens. */
function screen<K extends keyof Screens>(name: K): () => Promise<{ default: Screens[K] }> {
  return async () => ({ default: (await parts()).screens[name] });
}

export default defineRest({
  description: m("hosting.description"),
  icon: Briefcase,
  settings: [
    {
      id: "general",
      title: m("hosting.settings.general"),
      description: m("hosting.settings.generalHelp"),
      page: screen("general"),
      permission: "core.module.read",
    },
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
      start: true,
      run: ({ navigate }) => navigate("/hosting/open"),
    },
    {
      id: "new-plan",
      label: m("hosting.commands.newPlan"),
      icon: Plus,
      keywords: ["package"],
      permission: "hosting.plan.create",
      start: true,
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
      tab: async () => ({ default: await accountTab() }),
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
