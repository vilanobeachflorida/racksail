import { ListChecks, Mail, Plus } from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineModule } from "../types";
import type messages from "./messages/en.json";

const m = messageIds<typeof messages>();

// The screens load as one chunk, the first time any of them shows.
const screens = () => import("./screens/all");
type Screens = Awaited<ReturnType<typeof screens>>;
const screen = (name: keyof Screens) => () => screens().then((s) => ({ default: s[name] }));

const read = "mail.domain.read";

export default defineModule({
  id: "mail",
  name: m("mail.name"),
  description: m("mail.description"),
  icon: Mail,
  nav: [{ id: "mail", label: m("mail.nav.mail"), icon: Mail, to: "/", permission: read }],
  routes: [
    { path: "/", title: m("mail.routes.overview"), screen: screen("Overview") },
    {
      path: "/domains",
      title: m("mail.routes.domains"),
      screen: screen("Overview"),
    },
    {
      path: "/domains/new",
      title: m("mail.routes.newDomain"),
      screen: screen("NewDomain"),
    },
    {
      path: "/domains/$domainId",
      title: m("mail.routes.domain"),
      screen: screen("Domain"),
    },
    {
      path: "/mailboxes",
      title: m("mail.routes.mailboxes"),
      screen: screen("Mailboxes"),
    },
    {
      path: "/mailboxes/new",
      title: m("mail.routes.newMailbox"),
      screen: screen("NewMailbox"),
    },
    {
      path: "/mailboxes/$mailboxId",
      title: m("mail.routes.mailbox"),
      screen: screen("Mailbox"),
    },
    {
      path: "/aliases",
      title: m("mail.routes.aliases"),
      screen: screen("Aliases"),
    },
    {
      path: "/aliases/new",
      title: m("mail.routes.newAlias"),
      screen: screen("NewAlias"),
    },
    {
      path: "/autoresponders",
      title: m("mail.routes.autoresponders"),
      screen: screen("Autoresponders"),
    },
    {
      path: "/autoresponders/new",
      title: m("mail.routes.newAutoresponder"),
      screen: screen("NewAutoresponder"),
    },
    {
      path: "/filters",
      title: m("mail.routes.filters"),
      screen: screen("Filters"),
    },
    {
      path: "/filters/new",
      title: m("mail.routes.newFilter"),
      screen: screen("NewFilter"),
    },
    { path: "/spam", title: m("mail.routes.spam"), screen: screen("Spam") },
    {
      path: "/deliverability",
      title: m("mail.routes.deliverability"),
      screen: screen("Deliverability"),
    },
    { path: "/trace", title: m("mail.routes.trace"), screen: screen("Trace") },
    { path: "/queue", title: m("mail.routes.queue"), screen: screen("Queue") },
    {
      path: "/reports",
      title: m("mail.routes.reports"),
      screen: screen("Reports"),
    },
  ],
  homeCards: [
    {
      id: "mail",
      title: m("mail.cards.mail"),
      card: () => import("./cards/mail"),
      size: "small",
      permission: read,
    },
  ],
  settings: [
    {
      id: "server",
      title: m("mail.settings.server"),
      description: m("mail.settings.serverHelp"),
      page: screen("ServerSettings"),
      permission: "mail.server.read",
    },
    {
      id: "webmail",
      title: m("mail.settings.webmail"),
      description: m("mail.settings.webmailHelp"),
      page: screen("WebmailSettings"),
      permission: "mail.webmail.read",
    },
  ],
  settingsSections: [
    {
      id: "sending",
      page: "notifications",
      title: m("mail.settings.sending"),
      description: m("mail.settings.sendingHelp"),
      section: screen("Sending"),
      permission: "mail.server.read",
    },
  ],
  commands: [
    {
      id: "new-domain",
      label: m("mail.commands.newDomain"),
      icon: Plus,
      keywords: ["email", "domain", "mx"],
      permission: "mail.domain.create",
      run: ({ navigate }) => navigate("/mail/domains/new"),
    },
    {
      id: "new-mailbox",
      label: m("mail.commands.newMailbox"),
      icon: Plus,
      keywords: ["email", "account", "inbox"],
      permission: "mail.mailbox.create",
      run: ({ navigate }) => navigate("/mail/mailboxes/new"),
    },
    {
      id: "new-alias",
      label: m("mail.commands.newAlias"),
      icon: Plus,
      keywords: ["email", "forwarder", "redirect"],
      permission: "mail.alias.create",
      run: ({ navigate }) => navigate("/mail/aliases/new"),
    },
    {
      id: "new-autoresponder",
      label: m("mail.commands.newAutoresponder"),
      icon: Plus,
      keywords: ["email", "out of office", "vacation"],
      permission: "mail.autoresponder.create",
      run: ({ navigate }) => navigate("/mail/autoresponders/new"),
    },
    {
      id: "mailboxes",
      label: m("mail.commands.mailboxes"),
      keywords: ["email"],
      permission: "mail.mailbox.read",
      run: ({ navigate }) => navigate("/mail/mailboxes"),
    },
    {
      id: "trace",
      label: m("mail.commands.trace"),
      keywords: ["email", "delivered", "bounce", "log"],
      permission: read,
      run: ({ navigate }) => navigate("/mail/trace"),
    },
    {
      id: "queue",
      label: m("mail.commands.queue"),
      keywords: ["email", "postfix", "deferred"],
      permission: "mail.server.read",
      run: ({ navigate }) => navigate("/mail/queue"),
    },
    {
      id: "deliverability",
      label: m("mail.commands.deliverability"),
      icon: ListChecks,
      keywords: ["email", "spf", "dkim", "dmarc", "blocklist"],
      permission: read,
      run: ({ navigate }) => navigate("/mail/deliverability"),
    },
    {
      id: "spam",
      label: m("mail.commands.spam"),
      keywords: ["email", "junk", "quarantine"],
      permission: "mail.mailbox.read",
      run: ({ navigate }) => navigate("/mail/spam"),
    },
    {
      id: "reports",
      label: m("mail.commands.reports"),
      keywords: ["email", "dmarc", "tls"],
      permission: read,
      run: ({ navigate }) => navigate("/mail/reports"),
    },
  ],
  tabs: [
    {
      id: "account",
      kinds: ["core.account"],
      title: m("mail.tabs.account"),
      tab: () => import("./tabs/account"),
      permission: read,
    },
  ],
  resourceCommands: [
    {
      id: "deliverability",
      kinds: ["mail.domain"],
      label: m("mail.commands.checkDomain"),
      icon: ListChecks,
      run: ({ navigate, resource }) => navigate(`/mail/domains/${resource.id}?tab=deliverability`),
    },
    {
      id: "records",
      kinds: ["mail.domain"],
      label: m("mail.commands.domainRecords"),
      run: ({ navigate, resource }) => navigate(`/mail/domains/${resource.id}?tab=records`),
    },
    {
      id: "quarantine",
      kinds: ["mail.mailbox"],
      label: m("mail.commands.quarantineMailbox"),
      run: ({ navigate, resource }) => navigate(`/mail/mailboxes/${resource.id}?tab=quarantine`),
    },
    {
      id: "trace",
      kinds: ["mail.mailbox"],
      label: m("mail.commands.traceMailbox"),
      run: ({ navigate, resource }) => {
        const address = (resource.spec as { address?: string } | undefined)?.address ?? "";
        navigate(`/mail/trace?q=${encodeURIComponent(address)}`);
      },
    },
  ],
  inbox: [
    {
      codes: ["queue_backlog"],
      actions: () => [
        {
          id: "queue",
          label: m("mail.inbox.openQueue"),
          permission: "mail.server.read",
          run: ({ navigate }) => navigate("/mail/queue"),
        },
      ],
    },
    {
      codes: ["quarantine_held"],
      actions: () => [
        {
          id: "quarantine",
          label: m("mail.inbox.openQuarantine"),
          run: ({ navigate }) => navigate("/mail/spam"),
        },
      ],
    },
  ],
  assistantHints: [
    {
      id: "domain",
      kind: "mail.domain",
      description: m("mail.hints.domain"),
      examples: [m("mail.hints.domainSetUp"), m("mail.hints.domainSpam")],
    },
    {
      id: "mailbox",
      kind: "mail.mailbox",
      description: m("mail.hints.mailbox"),
      examples: [m("mail.hints.mailboxQuota"), m("mail.hints.mailboxQuarantine")],
    },
    {
      id: "alias",
      kind: "mail.alias",
      description: m("mail.hints.alias"),
      examples: [m("mail.hints.aliasForward")],
    },
    {
      id: "module",
      description: m("mail.hints.module"),
      examples: [m("mail.hints.moduleTrace"), m("mail.hints.moduleQueue")],
    },
  ],
});
