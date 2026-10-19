import { Container, ExternalLink, FileCode, Layers, Plus, Upload } from "lucide-react";
import { defineModule } from "../types";
import { messages as m } from "./messages";
import type { AppStatus } from "./model";

const app = "containers.app";
const stack = "containers.stack";
const workloads = [app, stack] as const;

export default defineModule({
  id: "containers",
  name: m.name,
  description: m.description,
  icon: Container,
  nav: [{ id: "apps", label: m.nav, icon: Container, to: "/", permission: `${app}.read` }],
  routes: [
    { path: "/", title: m.routeApps, screen: () => import("./apps") },
    { path: "/install", title: m.routeInstall, screen: () => import("./install") },
  ],
  homeCards: [
    {
      id: "apps",
      title: m.cardTitle,
      card: () => import("./home-card"),
      size: "small",
      permission: `${app}.read`,
    },
  ],
  settings: [
    {
      id: "engine",
      title: m.settingsEngine,
      description: m.settingsEngineHelp,
      page: () => import("./engine"),
      permission: "containers.engine.read",
    },
  ],
  commands: [
    {
      id: "install",
      label: m.commandInstall,
      icon: Plus,
      keywords: ["docker", "podman", "image", "container"],
      permission: `${app}.create`,
      run: ({ navigate }) => navigate("/containers/install"),
    },
    {
      id: "compose",
      label: m.commandCompose,
      icon: Layers,
      keywords: ["docker-compose", "compose", "stack", "yaml"],
      permission: `${stack}.create`,
      run: ({ navigate }) => navigate("/containers/install?source=compose"),
    },
    {
      id: "template",
      label: m.commandTemplate,
      icon: FileCode,
      keywords: ["unraid", "template", "xml", "community apps"],
      permission: `${app}.create`,
      run: ({ navigate }) => navigate("/containers/install?source=template"),
    },
  ],
  tabs: [
    {
      id: "logs",
      kinds: workloads,
      title: m.tabLogs,
      tab: () => import("./logs-tab"),
      order: 10,
    },
    {
      id: "console",
      kinds: workloads,
      title: m.tabConsole,
      tab: () => import("./console-tab"),
      order: 20,
      permission: "containers.app.exec",
    },
    {
      id: "usage",
      kinds: workloads,
      title: m.tabUsage,
      tab: () => import("./usage-tab"),
      order: 30,
    },
    {
      id: "updates",
      kinds: workloads,
      title: m.tabUpdates,
      tab: () => import("./updates-tab"),
      order: 40,
    },
    {
      id: "compose",
      kinds: [stack],
      title: m.tabCompose,
      tab: () => import("./compose-tab"),
      order: 5,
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
                label: m.inboxUpdate,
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
      label: m.commandOpenWeb,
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
      description: m.hintModule,
      examples: [m.hintModuleInstall, m.hintModuleUpdates],
    },
    {
      id: "app",
      kind: app,
      description: m.hintApp,
      examples: [m.hintAppRestarts, m.hintAppPublish],
    },
    {
      id: "update",
      kind: app,
      action: "apply_update",
      description: m.hintUpdate,
      examples: [m.hintUpdateExample],
    },
    { id: "stack", kind: stack, description: m.hintStack, examples: [m.hintStackExample] },
    {
      id: "network",
      kind: "containers.network",
      description: m.hintNetwork,
      examples: [m.hintNetworkExample],
    },
    {
      id: "engine",
      kind: "containers.engine",
      description: m.hintEngine,
      examples: [m.hintEngineExample],
      permission: "containers.engine.read",
    },
  ],
});
