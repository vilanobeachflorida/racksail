/*
 * What the module's rest needs, kept apart from the screens' code so the
 * rest, which loads with the shell, stays small.
 */

/** The module's kinds, and the kinds it measures, by what they are. */
export const kindNames = {
  profile: "performance.profile",
  preset: "performance.preset",
  comparison: "performance.comparison",
  capacityTest: "performance.capacity_test",
  objectCache: "performance.object_cache",
  images: "performance.image_optimization",
  site: "web.site",
  server: "databases.server",
} as const;

/** Where the module's screens are. */
export const paths = {
  overview: "/performance",
  suggestions: "/performance/suggestions",
  presets: "/performance/presets",
  comparisons: "/performance/comparisons",
  capacity: "/performance/capacity",
  newCapacityTest: "/performance/capacity?new=1",
  comparison: (id: string) => `/performance/comparisons/${encodeURIComponent(id)}`,
  capacityTest: (id: string) => `/performance/capacity/${encodeURIComponent(id)}`,
  suggestionsFor: (target: string) =>
    `/performance/suggestions?target=${encodeURIComponent(target)}`,
} as const;
