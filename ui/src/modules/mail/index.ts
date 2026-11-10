import { Mail } from "lucide-react";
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
  rest: () => import("./rest"),
});
