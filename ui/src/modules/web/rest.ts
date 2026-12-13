import { Globe, List, Plus, Rocket, ScrollText, ShieldCheck } from "lucide-react";
import { defineRest } from "../types";
import { m } from "./messages";

export default defineRest({
  description: m("web.description"),
  icon: Globe,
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
      start: true,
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
    {
      id: "upload-certificate",
      label: m("web.command.uploadCertificate"),
      icon: ShieldCheck,
      keywords: ["ssl", "tls", "https", "certificate", "key"],
      permission: "web.certificate.create",
      run: ({ navigate }) => navigate("/web/certificates/new"),
    },
    {
      id: "certificates",
      label: m("web.command.certificates"),
      icon: ShieldCheck,
      keywords: ["ssl", "tls", "https", "expiry"],
      permission: "web.certificate.read",
      run: ({ navigate }) => navigate("/web/certificates"),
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
