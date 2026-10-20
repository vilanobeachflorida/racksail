// Every icon here is part of what the shell loads before it renders, so
// the module's actions use icons the shell or other modules load already,
// or small ones.
import {
  Bell,
  BriefcaseBusiness,
  CreditCard,
  Gauge,
  Handshake,
  Package,
  Pause,
  Plus,
  Users,
} from "lucide-react";
import type { ComponentType } from "react";
import { messageIds } from "@/lib/messages";
import { defineModule } from "../types";
import type messages from "./messages/en.json";

const m = messageIds<typeof messages>();

type Screens = typeof import("./parts").screens;

/** Loads one of the module's screens or settings pages, which load together. */
function screen<K extends keyof Screens>(name: K): () => Promise<{ default: Screens[K] }> {
  return async () => ({ default: (await import("./parts")).screens[name] });
}

/**
 * Loads a part of the module that shows outside its screens, such as its
 * home card or its tab on accounts, on its own, with the words of its
 * screens and, unless panel is false, the words of the panel's screens,
 * for the change dialogs and values it shows.
 */
function worded<P extends object>(
  load: () => Promise<{ default: ComponentType<P> }>,
  panel = true,
): () => Promise<{ default: ComponentType<P> }> {
  return async () => {
    const [part, words] = await Promise.all([load(), import("./words")]);
    return { default: words.withScreenWords(part.default, { panel }) };
  };
}

export default defineModule({
  id: "hosting",
  name: m("hosting.name"),
  description: m("hosting.description"),
  icon: BriefcaseBusiness,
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
      icon: Package,
      to: "/plans",
      order: 1,
      permission: "hosting.plan.read",
    },
    {
      id: "resellers",
      label: m("hosting.nav.resellers"),
      icon: Handshake,
      to: "/resellers",
      order: 2,
      permission: "hosting.reseller.read",
    },
  ],
  routes: [
    {
      path: "/",
      title: m("hosting.customers.title"),
      screen: screen("customers"),
    },
    {
      path: "/customers",
      title: m("hosting.customers.title"),
      screen: screen("customers"),
    },
    {
      path: "/open",
      title: m("hosting.open.title"),
      screen: screen("open"),
    },
    {
      path: "/customers/$customerId",
      title: m("hosting.routes.customer"),
      screen: screen("customer"),
    },
    {
      path: "/customers/$customerId/edit",
      title: m("hosting.routes.customerEdit"),
      screen: screen("customerEdit"),
    },
    {
      path: "/plans",
      title: m("hosting.plans.title"),
      screen: screen("plans"),
    },
    {
      path: "/plans/new",
      title: m("hosting.plans.new"),
      screen: screen("plan"),
    },
    {
      path: "/plans/$planId",
      title: m("hosting.routes.plan"),
      screen: screen("plan"),
    },
    {
      path: "/resellers",
      title: m("hosting.resellers.title"),
      screen: screen("resellers"),
    },
    {
      path: "/resellers/new",
      title: m("hosting.resellers.new"),
      screen: screen("resellerEdit"),
    },
    {
      path: "/resellers/$resellerId",
      title: m("hosting.routes.reseller"),
      screen: screen("reseller"),
    },
    {
      path: "/resellers/$resellerId/edit",
      title: m("hosting.routes.resellerEdit"),
      screen: screen("resellerEdit"),
    },
    {
      path: "/usage",
      title: m("hosting.usage.title"),
      screen: screen("usage"),
    },
    {
      path: "/suspensions",
      title: m("hosting.suspensions.title"),
      screen: screen("suspensions"),
    },
  ],
  homeCards: [
    {
      id: "business",
      title: m("hosting.cards.title"),
      card: worded(() => import("./cards/business"), false),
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
      keywords: ["new customer", "provision", "sign up", "hosting account"],
      permission: "core.account.create",
      run: ({ navigate }) => navigate("/hosting/open"),
    },
    {
      id: "new-plan",
      label: m("hosting.commands.plan"),
      icon: Package,
      keywords: ["package", "hosting plan", "limits"],
      permission: "hosting.plan.create",
      run: ({ navigate }) => navigate("/hosting/plans/new"),
    },
    {
      id: "new-reseller",
      label: m("hosting.commands.reseller"),
      icon: Handshake,
      keywords: ["white label", "allocation"],
      permission: "hosting.reseller.create",
      run: ({ navigate }) => navigate("/hosting/resellers/new"),
    },
    {
      id: "usage",
      label: m("hosting.commands.usage"),
      icon: Gauge,
      keywords: ["quota", "limits", "over limit", "bandwidth"],
      permission: "hosting.customer.read",
      run: ({ navigate }) => navigate("/hosting/usage"),
    },
    {
      id: "suspensions",
      label: m("hosting.commands.suspensions"),
      icon: Pause,
      keywords: ["suspended", "terminated", "throttled", "unsuspend"],
      permission: "hosting.customer.read",
      run: ({ navigate }) => navigate("/hosting/suspensions"),
    },
    {
      id: "notice",
      label: m("hosting.commands.notice"),
      icon: Bell,
      keywords: ["maintenance", "incident", "announcement", "email customers"],
      permission: "hosting.notice.create",
      run: ({ navigate }) => navigate("/hosting/notices/new"),
    },
  ],
  tabs: [
    {
      id: "account",
      kinds: ["core.account"],
      title: m("hosting.tab.title"),
      tab: worded(() => import("./tabs/account")),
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
          icon: Pause,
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
          icon: CreditCard,
          permission: "hosting.billing.read",
          run: ({ navigate }) => navigate("/settings/hosting/billing"),
        },
      ],
    },
  ],
  assistantHints: [
    {
      id: "business",
      description: m("hosting.hints.business"),
      examples: [m("hosting.hints.businessClose"), m("hosting.hints.businessSuspended")],
      permission: "hosting.customer.read",
    },
    {
      id: "customer",
      kind: "hosting.customer",
      description: m("hosting.hints.customer"),
      examples: [m("hosting.hints.customerPlan"), m("hosting.hints.customerUsage")],
    },
    {
      id: "suspend",
      kind: "hosting.customer",
      action: "suspend",
      description: m("hosting.hints.suspend"),
      examples: [m("hosting.hints.suspendExample")],
      permission: "hosting.customer.suspend",
    },
    {
      id: "plan",
      kind: "hosting.plan",
      description: m("hosting.hints.plan"),
      examples: [m("hosting.hints.planExample")],
      permission: "hosting.plan.create",
    },
    {
      id: "reseller",
      kind: "hosting.reseller",
      description: m("hosting.hints.reseller"),
      examples: [m("hosting.hints.resellerExample")],
      permission: "hosting.reseller.update",
    },
    {
      id: "notice",
      kind: "hosting.notice",
      action: "send",
      description: m("hosting.hints.notice"),
      examples: [m("hosting.hints.noticeExample")],
      permission: "hosting.notice.send",
    },
  ],
});
