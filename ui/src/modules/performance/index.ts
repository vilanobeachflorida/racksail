import { Activity, Gauge, GitCompare, ListChecks, SlidersHorizontal } from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineModule } from "../types";
import type messages from "./messages/en.json";

const m = messageIds<typeof messages>();

export default defineModule({
  id: "performance",
  name: m("performance.name"),
  nav: [
    // The rail keeps an entry lit while any screen below it shows, so the
    // first one is named for the whole module.
    {
      id: "overview",
      label: m("performance.nav.overview"),
      icon: Gauge,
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
  rest: () => import("./rest"),
});
