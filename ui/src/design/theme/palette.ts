import { mix } from "./color";
import { themeSpec } from "./spec";
import type { Palette } from "./types";
import { paletteKeys } from "./types";

// Apart from the checks, which only the theme editor runs, so applying a
// theme loads the renderer without them.

/**
 * Every color token of a palette by name: the ones themes set, chart1 to
 * chartN and the derived ones, as internal/theme computes them.
 */
export function paletteColors(palette: Palette): Record<string, string> {
  const colors: Record<string, string> = {};
  for (const key of paletteKeys) {
    const value = palette[key];
    if (typeof value === "string") {
      colors[key] = value;
    }
  }
  (palette.chart ?? []).forEach((c, i) => {
    colors[`chart${i + 1}`] = c;
  });
  for (const d of themeSpec.derivations) {
    const from = colors[d.from];
    const over = colors[d.over];
    const mixed = from && over ? mix(from, over, d.share) : null;
    if (mixed) {
      colors[d.name] = mixed;
    }
  }
  return colors;
}
