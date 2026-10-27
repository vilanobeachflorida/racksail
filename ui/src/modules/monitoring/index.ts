import {
  Activity,
  BarChart3,
  Bell,
  BellPlus,
  Bot,
  HeartPulse,
  History,
  Plus,
  ScrollText,
  ShieldAlert,
} from "lucide-react";
import { defineModule } from "../types";
import { m } from "./ids";

type Routes = typeof import("./routes");

const lazy = () => import("./lazy");

const screen = (name: keyof Routes) => () =>
  lazy()
    .then((l) => l.routes())
    .then((routes) => ({ default: routes[name] }));

const go =
  (to: string) =>
  ({ navigate }: { navigate: (to: string) => void }) =>
    navigate(to);

export default defineModule({
  id: "monitoring",
  name: m("monitoring.name"),
  description: m("monitoring.description"),
  icon: Activity,
  nav: [
    // The rail keeps an entry lit while any screen below it shows, so the
    // first one is named for the whole module.
    { id: "overview", label: m("monitoring.nav.overview"), icon: Activity, to: "/", order: 1 },
    {
      id: "services",
      label: m("monitoring.nav.services"),
      icon: HeartPulse,
      to: "/services",
      order: 2,
    },
    {
      id: "timeline",
      label: m("monitoring.nav.timeline"),
      icon: History,
      to: "/timeline",
      order: 3,
    },
    { id: "logs", label: m("monitoring.nav.logs"), icon: ScrollText, to: "/logs", order: 4 },
    {
      id: "alerts",
      label: m("monitoring.nav.alerts"),
      icon: Bell,
      to: "/alerts",
      order: 5,
      permission: "monitoring.alert_rule.read",
    },
    {
      id: "security",
      label: m("monitoring.nav.security"),
      icon: ShieldAlert,
      to: "/security",
      order: 6,
      permission: "monitoring.server.read",
    },
  ],
  routes: [
    { path: "/", title: m("monitoring.nav.overview"), screen: screen("Overview") },
    { path: "/services", title: m("monitoring.nav.services"), screen: screen("Services") },
    { path: "/timeline", title: m("monitoring.nav.timeline"), screen: screen("Timeline") },
    { path: "/logs", title: m("monitoring.nav.logs"), screen: screen("Logs") },
    { path: "/alerts", title: m("monitoring.nav.alerts"), screen: screen("Alerts") },
    { path: "/security", title: m("monitoring.nav.security"), screen: screen("Security") },
  ],
  homeCards: [
    {
      id: "health",
      title: m("monitoring.card.title"),
      card: () => lazy().then((l) => l.card()),
      size: "medium",
      order: 10,
    },
  ],
  settings: [
    {
      id: "settings",
      title: m("monitoring.settings.title"),
      description: m("monitoring.settings.description"),
      page: screen("Settings"),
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
      run: go("/monitoring/checks/new"),
    },
    {
      id: "new-alert",
      label: m("monitoring.command.newAlert"),
      icon: BellPlus,
      keywords: ["notify", "threshold", "page", "warning"],
      permission: "monitoring.alert_rule.create",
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
