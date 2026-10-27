import {
  Activity,
  Gauge,
  GitCompare,
  LayoutDashboard,
  ListChecks,
  SlidersHorizontal,
} from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineModule } from "../types";
import { kindNames, paths } from "./links";
import type messages from "./messages/en.json";

const m = messageIds<typeof messages>();

export default defineModule({
  id: "performance",
  name: m("performance.name"),
  description: m("performance.description"),
  icon: Gauge,
  nav: [
    {
      id: "overview",
      label: m("performance.nav.overview"),
      icon: LayoutDashboard,
      to: "/",
      order: 1,
    },
    {
      id: "suggestions",
      label: m("performance.nav.suggestions"),
      icon: ListChecks,
      to: "/suggestions",
      order: 2,
      permission: "performance.profile.read",
    },
    {
      id: "comparisons",
      label: m("performance.nav.comparisons"),
      icon: GitCompare,
      to: "/comparisons",
      order: 3,
      permission: "performance.comparison.read",
    },
    {
      id: "presets",
      label: m("performance.nav.presets"),
      icon: SlidersHorizontal,
      to: "/presets",
      order: 4,
      permission: "performance.preset.read",
    },
    {
      id: "capacity",
      label: m("performance.nav.capacity"),
      icon: Activity,
      to: "/capacity",
      order: 5,
      permission: "performance.capacity_test.read",
    },
  ],
  routes: [
    { path: "/", title: m("performance.route.overview"), screen: () => import("./overview") },
    {
      path: "/suggestions",
      title: m("performance.route.suggestions"),
      screen: () => import("./suggestions"),
    },
    {
      path: "/comparisons",
      title: m("performance.route.comparisons"),
      screen: () => import("./comparisons"),
    },
    {
      path: "/comparisons/$comparisonId",
      title: m("performance.route.comparison"),
      screen: () => import("./comparison"),
    },
    { path: "/presets", title: m("performance.route.presets"), screen: () => import("./presets") },
    {
      path: "/capacity",
      title: m("performance.route.capacity"),
      screen: () => import("./capacity"),
    },
    {
      path: "/capacity/$testId",
      title: m("performance.route.capacityTest"),
      screen: () => import("./capacity-test"),
    },
  ],
  homeCards: [
    {
      id: "suggestions",
      title: m("performance.home.title"),
      card: () => import("./home-card"),
      size: "small",
      order: 40,
      permission: "performance.profile.read",
    },
  ],
  settings: [
    {
      id: "general",
      title: m("performance.settings.title"),
      description: m("performance.settings.description"),
      page: () => import("./settings"),
      permission: "core.module.read",
    },
  ],
  commands: [
    {
      id: "suggestions",
      label: m("performance.command.suggestions"),
      icon: ListChecks,
      keywords: ["slow", "speed", "tune", "recommendations"],
      permission: "performance.profile.read",
      run: ({ navigate }) => navigate(paths.suggestions),
    },
    {
      id: "capacity-test",
      label: m("performance.command.capacityTest"),
      icon: Activity,
      keywords: ["load test", "benchmark", "visitors"],
      permission: "performance.capacity_test.create",
      run: ({ navigate }) => navigate(paths.newCapacityTest),
    },
    {
      id: "presets",
      label: m("performance.command.presets"),
      icon: SlidersHorizontal,
      keywords: ["wordpress", "woocommerce", "laravel", "magento", "tuning"],
      permission: "performance.preset.read",
      run: ({ navigate }) => navigate(paths.presets),
    },
  ],
  tabs: [
    {
      id: "site-performance",
      kinds: [kindNames.site, kindNames.server],
      title: m("performance.tab.performance"),
      tab: () => import("./target-tab"),
      order: 15,
      permission: "performance.profile.read",
    },
  ],
  resourceCommands: [
    {
      id: "suggestions",
      kinds: [kindNames.site, kindNames.server],
      label: m("performance.command.suggestionsFor"),
      icon: ListChecks,
      keywords: ["slow", "speed", "performance"],
      permission: "performance.profile.read",
      run: ({ navigate, resource }) => navigate(paths.suggestionsFor(resource.id)),
    },
  ],
  inbox: [
    {
      codes: ["suggestions"],
      actions: (item) =>
        item.subject
          ? [
              {
                id: "suggestions",
                label: m("performance.inbox.seeSuggestions"),
                run: ({ navigate }) => navigate(paths.suggestionsFor(item.subject ?? "")),
              },
            ]
          : [],
    },
    {
      codes: ["worse"],
      actions: (item) =>
        item.subject
          ? [
              {
                id: "comparison",
                label: m("performance.inbox.seeComparison"),
                permission: "performance.comparison.read",
                run: ({ navigate }) => navigate(paths.comparison(item.subject ?? "")),
              },
            ]
          : [],
    },
  ],
  assistantHints: [
    {
      id: "module",
      description: m("performance.hint.module"),
      examples: [m("performance.hint.module.example1"), m("performance.hint.module.example2")],
    },
    {
      id: "site",
      kind: kindNames.site,
      description: m("performance.hint.site"),
      examples: [m("performance.hint.site.example1")],
    },
    {
      id: "roll-back",
      kind: kindNames.comparison,
      action: "roll_back",
      description: m("performance.hint.rollBack"),
      examples: [m("performance.hint.rollBack.example1")],
      permission: "performance.comparison.roll_back",
    },
  ],
});
