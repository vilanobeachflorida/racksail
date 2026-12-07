import {
  Activity,
  BarChart3,
  Bell,
  BellPlus,
  Bot,
  HeartPulse,
  Plus,
  ScrollText,
  ShieldAlert,
} from "lucide-react";
import { defineRest } from "../types";
import { m } from "./ids";

const lazy = () => import("./lazy");

/**
 * The kinds whose resources monitoring records metrics about, as modules
 * name them to it: what runs for an account, a site, an app, a VM or
 * another service, with its requests and health checks, and the checks
 * people add.
 */
export const metricKinds: readonly string[] = [
  "ai.local",
  "builder.recipe",
  "cluster.server",
  "containers.app",
  "containers.stack",
  "core.account",
  "databases.adminer",
  "databases.server",
  "files.shell",
  "home.mesh",
  "home.ups",
  "home.vpn",
  "hosting.customer",
  "mail.webmail",
  "monitoring.check",
  "shares.share",
  "storage.pool",
  "vms.machine",
  "web.preview",
  "web.site",
];

const go =
  (to: string) =>
  ({ navigate }: { navigate: (to: string) => void }) =>
    navigate(to);

export default defineRest({
  description: m("monitoring.description"),
  icon: Activity,
  settings: [
    {
      id: "settings",
      title: m("monitoring.settings.title"),
      description: m("monitoring.settings.description"),
      page: () =>
        lazy()
          .then((l) => l.routes())
          .then((routes) => ({ default: routes.Settings })),
      permission: "monitoring.settings.read",
    },
  ],
  commands: [
    {
      id: "overview",
      label: m("monitoring.command.overview"),
      icon: Activity,
      keywords: ["metrics", "cpu", "memory", "load", "health", "graphs"],
      run: go("/monitoring"),
    },
    {
      id: "logs",
      label: m("monitoring.command.logs"),
      icon: ScrollText,
      keywords: ["journal", "journalctl", "errors", "tail", "access log"],
      run: go("/monitoring/logs"),
    },
    {
      id: "services",
      label: m("monitoring.command.services"),
      icon: HeartPulse,
      keywords: ["uptime", "down", "status", "health checks"],
      run: go("/monitoring/services"),
    },
    {
      id: "new-check",
      label: m("monitoring.command.newCheck"),
      icon: Plus,
      keywords: ["uptime", "ping", "certificate", "http", "tcp", "dns"],
      permission: "monitoring.check.create",
      start: true,
      run: go("/monitoring/checks/new"),
    },
    {
      id: "new-alert",
      label: m("monitoring.command.newAlert"),
      icon: BellPlus,
      keywords: ["notify", "threshold", "page", "warning"],
      permission: "monitoring.alert_rule.create",
      start: true,
      run: go("/monitoring/alert-rules/new"),
    },
    {
      id: "security",
      label: m("monitoring.command.security"),
      icon: ShieldAlert,
      keywords: ["updates", "cve", "vulnerabilities", "osv", "sign-ins", "attacks"],
      permission: "monitoring.server.read",
      run: go("/monitoring/security"),
    },
  ],
  tabs: [
    {
      id: "metrics",
      kinds: metricKinds,
      title: m("monitoring.tabs.metrics"),
      tab: () => lazy().then((l) => l.resourceMetrics()),
      order: 19,
    },
    {
      id: "analytics",
      kinds: ["web.site"],
      title: m("monitoring.tabs.analytics"),
      tab: () => lazy().then((l) => l.siteAnalytics()),
      order: 20,
      permission: "web.site.read",
    },
    {
      id: "bots",
      kinds: ["web.site"],
      title: m("monitoring.tabs.bots"),
      tab: () => lazy().then((l) => l.siteBots()),
      order: 21,
      permission: "web.site.read",
    },
  ],
  resourceCommands: [
    {
      id: "analytics",
      kinds: ["web.site"],
      label: m("monitoring.command.siteAnalytics"),
      icon: BarChart3,
      keywords: ["visitors", "traffic", "pages", "referrers", "countries"],
      permission: "web.site.read",
      run: ({ navigate, resource }) =>
        navigate(`/web/sites/${encodeURIComponent(resource.id)}?tab=monitoring.analytics`),
    },
    {
      id: "bots",
      kinds: ["web.site"],
      label: m("monitoring.command.siteBots"),
      icon: Bot,
      keywords: ["crawlers", "ai", "robots.txt", "scrapers"],
      permission: "web.site.read",
      run: ({ navigate, resource }) =>
        navigate(`/web/sites/${encodeURIComponent(resource.id)}?tab=monitoring.bots`),
    },
  ],
  inbox: [
    {
      codes: ["security_updates", "runtime_vulnerabilities"],
      actions: () => [
        {
          id: "security",
          label: m("monitoring.inbox.openSecurity"),
          icon: ShieldAlert,
          permission: "monitoring.server.read",
          run: ({ navigate }) => navigate("/monitoring/security"),
        },
      ],
    },
    {
      source: "core",
      codes: ["alert"],
      actions: (item) => {
        const type = item.event?.type ?? "";
        if (type.startsWith("monitoring.alert.") || type.startsWith("monitoring.warning.")) {
          return [
            {
              id: "alerts",
              label: m("monitoring.inbox.openAlerts"),
              icon: Bell,
              permission: "monitoring.alert_rule.read",
              run: ({ navigate }) => navigate("/monitoring/alerts"),
            },
          ];
        }
        if (type.startsWith("monitoring.check.") || type.startsWith("monitoring.service.")) {
          return [
            {
              id: "services",
              label: m("monitoring.inbox.openServices"),
              icon: HeartPulse,
              run: ({ navigate }) => navigate("/monitoring/services"),
            },
          ];
        }
        return [];
      },
    },
  ],
  assistantHints: [
    {
      id: "overview",
      description: m("monitoring.hints.overview"),
      examples: [m("monitoring.hints.overview.slow"), m("monitoring.hints.overview.disk")],
    },
    {
      id: "checks",
      kind: "monitoring.check",
      description: m("monitoring.hints.checks"),
      examples: [m("monitoring.hints.checks.page"), m("monitoring.hints.checks.certificate")],
      permission: "monitoring.check.create",
    },
    {
      id: "alerts",
      kind: "monitoring.alert_rule",
      description: m("monitoring.hints.alerts"),
      examples: [m("monitoring.hints.alerts.disk"), m("monitoring.hints.alerts.backups")],
      permission: "monitoring.alert_rule.create",
    },
    {
      id: "site-analytics",
      kind: "web.site",
      description: m("monitoring.hints.analytics"),
      examples: [m("monitoring.hints.analytics.pages"), m("monitoring.hints.analytics.bots")],
      permission: "web.site.read",
    },
  ],
});
