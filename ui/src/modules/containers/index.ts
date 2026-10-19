import { Container, ExternalLink, FileCode, Layers, Plus, Upload } from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineModule } from "../types";
import type entry from "./messages/en.json";
import type { AppStatus } from "./model";

// Only the entry catalog's words: this file loads with the shell, and the
// screens' words with the first screen.
const m = messageIds<typeof entry>();

const app = "containers.app";
const stack = "containers.stack";

export default defineModule({
  id: "containers",
  name: m("containers.name"),
  description: m("containers.description"),
  icon: Container,
  nav: [
    {
      id: "apps",
      label: m("containers.nav.apps"),
      icon: Container,
      to: "/",
      permission: `${app}.read`,
    },
  ],
  // An app's and a stack's own screens take the paths of the generic ones,
  // and their new forms the install screen.
  routes: [
    { path: "/", title: m("containers.route.apps"), screen: () => import("./apps") },
    { path: "/install", title: m("containers.route.install"), screen: () => import("./install") },
    { path: "/apps/new", title: m("containers.route.install"), screen: () => import("./install") },
    { path: "/apps/$appId", title: m("containers.route.app"), screen: () => import("./app") },
    { path: "/apps/$appId/edit", title: m("containers.route.app"), screen: () => import("./app") },
    {
      path: "/stacks/new",
      title: m("containers.route.addStack"),
      screen: () => import("./install"),
    },
    {
      path: "/stacks/$stackId",
      title: m("containers.route.stack"),
      screen: () => import("./stack"),
    },
    {
      path: "/stacks/$stackId/edit",
      title: m("containers.route.stack"),
      screen: () => import("./stack"),
    },
  ],
  homeCards: [
    {
      id: "apps",
      title: m("containers.card.title"),
      card: () => import("./home-card"),
      size: "small",
      permission: `${app}.read`,
    },
  ],
  settings: [
    {
      id: "engine",
      title: m("containers.settings.engine"),
      description: m("containers.settings.engine.description"),
      page: () => import("./engine"),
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
      run: ({ navigate }) => navigate("/containers/install"),
    },
    {
      id: "compose",
      label: m("containers.command.compose"),
      icon: Layers,
      keywords: ["docker-compose", "compose", "stack", "yaml"],
      permission: `${stack}.create`,
      run: ({ navigate }) => navigate("/containers/install?source=compose"),
    },
    {
      id: "template",
      label: m("containers.command.template"),
      icon: FileCode,
      keywords: ["unraid", "template", "xml", "community apps"],
      permission: `${app}.create`,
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
                icon: Upload,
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
        const url = (resource.status as AppStatus | null)?.web?.url;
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
      examples: [m("containers.hint.module.install"), m("containers.hint.module.updates")],
    },
    {
      id: "app",
      kind: app,
      description: m("containers.hint.app"),
      examples: [m("containers.hint.app.restarts"), m("containers.hint.app.publish")],
    },
    {
      id: "update",
      kind: app,
      action: "apply_update",
      description: m("containers.hint.update"),
      examples: [m("containers.hint.update.example")],
    },
    {
      id: "stack",
      kind: stack,
      description: m("containers.hint.stack"),
      examples: [m("containers.hint.stack.example")],
    },
    {
      id: "network",
      kind: "containers.network",
      description: m("containers.hint.network"),
      examples: [m("containers.hint.network.example")],
    },
    {
      id: "engine",
      kind: "containers.engine",
      description: m("containers.hint.engine"),
      examples: [m("containers.hint.engine.example")],
      permission: "containers.engine.read",
    },
  ],
});
