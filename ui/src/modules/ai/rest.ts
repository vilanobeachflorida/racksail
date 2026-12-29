import { Cpu, Gauge, Sparkles, SquareTerminal } from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineRest } from "../types";
import { askAssistant } from "./ask";
import type entry from "./messages/en.json";
import type messages from "./messages/rest/en.json";

const m = messageIds<typeof entry & typeof messages>();

const lazy = () => import("./lazy");

const screen = (name: keyof typeof import("./routes")) => () =>
  lazy()
    .then((l) => l.routes())
    .then((routes) => ({ default: routes[name] }));

const go =
  (to: string) =>
  ({ navigate }: { navigate: (to: string) => void }) =>
    navigate(to);

const chat = "ai.chat.use";

// The kinds whose last deploy can fail and whose logs say why.
const deployed = ["web.site", "containers.app"];

export default defineRest({
  description: m("ai.description"),
  icon: Sparkles,
  settings: [
    { id: "ai", title: m("ai.name"), page: screen("Settings"), permission: "core.module.update" },
  ],
  commands: [
    {
      id: "model",
      label: m("ai.command.model"),
      icon: Cpu,
      keywords: ["llama", "llama.cpp", "gguf", "qwen", "local model", "offline", "download"],
      permission: "ai.model.create",
      start: true,
      run: go("/ai/models"),
    },
    {
      id: "provider",
      label: m("ai.command.provider"),
      icon: Sparkles,
      keywords: ["openai", "anthropic", "gemini", "api key", "llm", "provider", "ollama"],
      permission: "ai.provider.create",
      start: true,
      run: go("/ai/providers"),
    },
    {
      id: "terminal",
      label: m("ai.command.terminal"),
      icon: SquareTerminal,
      keywords: ["claude", "claude code", "subscription", "max", "pro", "anthropic", "terminal"],
      permission: "ai.terminal.open",
      start: true,
      run: go("/ai/terminal"),
    },
    {
      id: "usage",
      label: m("ai.command.usage"),
      icon: Gauge,
      keywords: ["tokens", "budget", "cost", "usage"],
      permission: "ai.usage.read",
      run: go("/ai/usage"),
    },
    {
      id: "diagnose",
      label: m("ai.command.diagnose"),
      icon: Sparkles,
      keywords: ["site down", "slow", "mail delivery", "dns", "certificate", "disk", "diagnose"],
      permission: chat,
      run: go("/ai/diagnostics"),
    },
  ],
  resourceCommands: [
    {
      id: "explain",
      kinds: ["*"],
      label: m("ai.command.explain"),
      icon: Sparkles,
      keywords: ["explain", "why", "assistant", "help"],
      permission: chat,
      run: ({ resource }) => askAssistant(`/explain @${resource.id}`),
    },
    {
      id: "fix",
      kinds: deployed,
      label: m("ai.command.fix"),
      icon: Sparkles,
      keywords: ["deploy", "build", "failed", "fix"],
      permission: chat,
      run: ({ resource }) => askAssistant(`/fix @${resource.id}`),
    },
    {
      id: "logs",
      kinds: deployed,
      label: m("ai.command.logs"),
      icon: Sparkles,
      keywords: ["logs", "errors", "explain"],
      permission: chat,
      run: ({ resource }) => askAssistant(`/logs @${resource.id}`),
    },
    {
      id: "index",
      kinds: ["databases.database"],
      label: m("ai.command.index"),
      icon: Sparkles,
      keywords: ["index", "slow query", "performance", "optimize"],
      permission: chat,
      run: ({ resource }) => askAssistant(`/index @${resource.id}`),
    },
  ],
  inbox: [
    {
      source: "*",
      codes: ["*"],
      actions: (item) => {
        // What an item says can come from the server's visitors or customers,
        // so it goes beside the question, which only names its subject.
        const about = item.subject ? ` @${item.subject}` : "";
        const said = [item.title, item.message].filter(Boolean).join("\n");
        const explain = {
          id: "explain",
          label: m("ai.inbox.explain"),
          icon: Sparkles,
          permission: chat,
          run: () => askAssistant(`/explain${about}`, said),
        };
        return item.code.includes("failed")
          ? [
              explain,
              {
                id: "fix",
                label: m("ai.inbox.fix"),
                icon: Sparkles,
                permission: chat,
                run: () => askAssistant(`/fix${about}`, said),
              },
            ]
          : [explain];
      },
    },
  ],
  overlays: [{ id: "ask", overlay: () => lazy().then((l) => l.overlay()), permission: chat }],
  slashCommands: [
    { name: "explain", description: m("ai.slash.explain") },
    { name: "fix", description: m("ai.slash.fix") },
    { name: "logs", description: m("ai.slash.logs") },
    { name: "index", description: m("ai.slash.index") },
    { name: "diagnose", description: m("ai.slash.diagnose") },
    { name: "docs", description: m("ai.slash.docs") },
    { name: "new", description: m("ai.slash.new") },
  ],
  assistantHints: [
    {
      id: "ai",
      description: m("ai.hint.module"),
      examples: [m("ai.hint.module.example")],
      permission: chat,
    },
    {
      id: "speed",
      kind: "ai.model",
      action: "speed_test",
      description: m("ai.hint.speed"),
      examples: [m("ai.hint.speed.example")],
      permission: "ai.model.speed_test",
    },
  ],
});
