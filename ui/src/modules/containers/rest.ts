import { Container, ExternalLink, Plus } from "lucide-react";
import { messageIds } from "@/lib/messages";
import { servedAt } from "@/lib/served";
import { defineRest } from "../types";
import type entry from "./messages/en.json";
import type messages from "./messages/rest/en.json";
import type { AppStatus } from "./model";

const m = messageIds<typeof entry & typeof messages>();

const app = "containers.app";
const stack = "containers.stack";

export default defineRest({
  description: m("containers.description"),
  icon: Container,
  // Accounts run their own apps and stacks, which their screen lists.
  tabs: [
    {
      id: "apps",
      kinds: ["core.account"],
      title: m("containers.kinds.app.plural"),
      tab: () => import("./screens").then((s) => s.accountApps()),
      order: 30,
      permission: `${app}.read`,
    },
  ],
  settings: [
    {
      id: "engine",
      title: m("containers.settings.engine"),
      description: m("containers.settings.engine.description"),
      page: () => import("./screens").then((s) => ({ default: s.EngineSettings })),
      permission: "containers.engine.read",
    },
  ],
  commands: [
    {
      id: "install",
      label: m("containers.command.install"),
      icon: Plus,
      keywords: ["docker", "podman", "image", "container"],
      permission: `${app}.create`,
      start: true,
      run: ({ navigate }) => navigate("/containers/install"),
    },
    {
      id: "compose",
      label: m("containers.command.compose"),
      icon: Plus,
      keywords: ["docker-compose", "compose", "stack", "yaml"],
      permission: `${stack}.create`,
      start: true,
      run: ({ navigate }) => navigate("/containers/install?source=compose"),
    },
    {
      id: "template",
      label: m("containers.command.template"),
      icon: Plus,
      keywords: ["unraid", "template", "xml", "community apps"],
      permission: `${app}.create`,
      start: true,
      run: ({ navigate }) => navigate("/containers/install?source=template"),
    },
  ],
  inbox: [
    {
      codes: ["update_available", "stack_update_available"],
      actions: (item) => {
        const kind = item.kind === stack ? stack : app;
        return item.subject
          ? [
              {
                id: "update",
                label: m("containers.inbox.action.update"),
                icon: Plus,
                permission: `${kind}.apply_update`,
                run: ({ navigate }) =>
                  navigate(
                    `/containers/${kind === stack ? "stacks" : "apps"}/${encodeURIComponent(item.subject ?? "")}?action=apply_update`,
                  ),
              },
            ]
          : [];
      },
    },
  ],
  resourceCommands: [
    {
      id: "open-web",
      kinds: [app],
      label: m("containers.command.openWeb"),
      icon: ExternalLink,
      keywords: ["web", "interface", "open", "url"],
      run: ({ resource, navigate }) => {
        const url = servedAt((resource.status as AppStatus | null)?.web);
        if (url) {
          window.open(url, "_blank", "noopener,noreferrer");
        } else {
          navigate(`/containers/apps/${encodeURIComponent(resource.id)}`);
        }
      },
    },
  ],
  assistantHints: [
    {
      id: "module",
      description: m("containers.hint.module"),
      examples: [m("containers.hint.module.install")],
    },
    {
      id: "app",
      kind: app,
      description: m("containers.hint.app"),
      examples: [m("containers.hint.app.restarts")],
    },
    {
      id: "stack",
      kind: stack,
      description: m("containers.hint.stack"),
      examples: [m("containers.hint.stack.example")],
    },
  ],
});
