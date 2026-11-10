import { Cpu, Gauge, Sparkles } from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineModule } from "../types";
import type messages from "./messages/en.json";

const m = messageIds<typeof messages>();

type Routes = typeof import("./routes");

const lazy = () => import("./lazy");

const screen = (name: keyof Routes) => () =>
  lazy()
    .then((l) => l.routes())
    .then((routes) => ({ default: routes[name] }));

const chat = "ai.chat.use";

// The dock can show on the first screen, so the entry names its panel and
// the command bar's slash commands; the rest of what the module adds is in
// rest.ts.
export default defineModule({
  id: "ai",
  name: m("ai.name"),
  nav: [
    // The rail keeps an entry lit while any screen below it shows.
    { id: "overview", label: m("ai.name"), icon: Sparkles, to: "/", order: 1, permission: chat },
    {
      id: "models",
      label: m("ai.nav.models"),
      icon: Cpu,
      to: "/models",
      order: 2,
      permission: "ai.model.read",
    },
    {
      id: "usage",
      label: m("ai.nav.usage"),
      icon: Gauge,
      to: "/usage",
      order: 3,
      permission: "ai.usage.read",
    },
  ],
  routes: [
    { path: "/", title: m("ai.name"), screen: screen("Overview") },
    { path: "/models", title: m("ai.nav.models"), screen: screen("Models") },
    { path: "/providers", title: m("ai.name"), screen: screen("Providers") },
    { path: "/access", title: m("ai.name"), screen: screen("Access") },
    { path: "/usage", title: m("ai.nav.usage"), screen: screen("Usage") },
    { path: "/diagnostics", title: m("ai.name"), screen: screen("Diagnostics") },
  ],
  homeCards: [
    {
      id: "assistant",
      title: m("ai.card.title"),
      card: () => import("./home-card"),
      size: "small",
      permission: chat,
    },
  ],
  assistant: {
    panel: () => lazy().then((l) => l.panel()),
    slashCommands: [
      { name: "explain", description: m("ai.slash.explain") },
      { name: "fix", description: m("ai.slash.fix") },
      { name: "logs", description: m("ai.slash.logs") },
      { name: "index", description: m("ai.slash.index") },
      { name: "diagnose", description: m("ai.slash.diagnose") },
      { name: "docs", description: m("ai.slash.docs") },
      { name: "new", description: m("ai.slash.new") },
    ],
  },
  rest: () => import("./rest"),
});
