import { Globe, List, Plus, Rocket, ScrollText } from "lucide-react";
import { defineModule } from "../types";
import { m } from "./messages";

export default defineModule({
  id: "web",
  name: m("web.name"),
  description: m("web.description"),
  icon: Globe,
  nav: [
    {
      id: "sites",
      label: m("web.nav.sites"),
      icon: Globe,
      to: "/",
      order: 10,
      permission: "web.site.read",
    },
  ],
  routes: [
    { path: "/", title: m("web.sites.title"), screen: () => import("./screens/sites") },
    { path: "/sites", title: m("web.sites.title"), screen: () => import("./screens/sites") },
    { path: "/sites/new", title: m("web.new.title"), screen: () => import("./screens/new-site") },
    { path: "/sites/$siteId", title: m("web.site.title"), screen: () => import("./screens/site") },
    ...(["deploys", "logs", "domains", "settings"] as const).map((tab) => ({
      path: `/sites/$siteId/${tab}`,
      title: m("web.site.title"),
      screen: () => import("./screens/site"),
    })),
  ],
  homeCards: [
    {
      id: "sites",
      title: m("web.card.title"),
      card: () => import("./screens/card"),
      size: "medium",
      order: 20,
      permission: "web.site.read",
    },
  ],
  settings: [
    {
      id: "runtimes",
      title: m("web.settings.runtimes.title"),
      description: m("web.settings.runtimes.description"),
      page: () => import("./screens/runtimes"),
      permission: "web.runtime.read",
    },
  ],
  commands: [
    {
      id: "new-site",
      label: m("web.command.newSite"),
      icon: Plus,
      keywords: ["website", "domain", "deploy", "wordpress", "git"],
      permission: "web.site.create",
      run: ({ navigate }) => navigate("/web/sites/new"),
    },
    {
      id: "sites",
      label: m("web.command.sites"),
      icon: List,
      keywords: ["websites", "domains", "hosting"],
      permission: "web.site.read",
      run: ({ navigate }) => navigate("/web"),
    },
  ],
  tabs: [
    {
      id: "sites",
      kinds: ["core.account"],
      title: m("web.tabs.sites"),
      tab: () => import("./screens/account-sites"),
      order: 10,
      permission: "web.site.read",
    },
  ],
  resourceCommands: [
    {
      id: "deploy",
      kinds: ["web.site"],
      label: m("web.command.deploy"),
      icon: Rocket,
      keywords: ["release", "publish"],
      permission: "web.site.deploy",
      run: ({ navigate, resource }) => navigate(`/web/sites/${resource.id}/deploys`),
    },
    {
      id: "logs",
      kinds: ["web.site"],
      label: m("web.command.logs"),
      icon: ScrollText,
      keywords: ["errors", "access"],
      permission: "web.site.read",
      run: ({ navigate, resource }) => navigate(`/web/sites/${resource.id}/logs`),
    },
  ],
  inbox: [
    {
      codes: ["legacy_runtime", "domains_waiting", "build_failed"],
      actions: (item) =>
        item.subject
          ? [
              {
                id: "open",
                label: m("web.inbox.open"),
                permission: "web.site.read",
                run: ({ navigate, item: it }) =>
                  navigate(
                    `/web/sites/${it.subject ?? ""}/${
                      it.code === "domains_waiting"
                        ? "domains"
                        : it.code === "build_failed"
                          ? "deploys"
                          : "settings"
                    }`,
                  ),
              },
            ]
          : [],
    },
  ],
  assistantHints: [
    {
      id: "sites",
      kind: "web.site",
      description: m("web.hints.sites"),
      examples: [m("web.hints.sitesSlow"), m("web.hints.sitesDown")],
      permission: "web.site.read",
    },
    {
      id: "deploy",
      kind: "web.site",
      action: "deploy",
      description: m("web.hints.deploy"),
      examples: [m("web.hints.deployFailed")],
      permission: "web.site.deploy",
    },
    {
      id: "runtimes",
      kind: "web.runtime",
      description: m("web.hints.runtimes"),
      examples: [m("web.hints.runtimesLegacy")],
      permission: "web.runtime.read",
    },
    {
      id: "previews",
      kind: "web.preview",
      description: m("web.hints.previews"),
      examples: [m("web.hints.previewsWhere")],
      permission: "web.preview.read",
    },
    {
      id: "run",
      kind: "web.site",
      action: "run",
      description: m("web.hints.run"),
      examples: [m("web.hints.runPlugins")],
      permission: "web.site.run",
    },
  ],
});
