import {
  bundledFonts,
  consolePairs,
  derivations,
  meanings,
  pairs,
  patterns,
  protectedPalettes,
  themes,
  translucentTokens,
} from "../themes.json";
import type { Theme, ThemeSpec } from "./types";

/**
 * The built-in themes and the rules themes are checked against, generated
 * from internal/theme by `racksail theme spec` so both sides agree. Only
 * what the renderer and the checks read is imported, part by part, so the
 * schema the editor checks theme files against and the layers the tests
 * compare stay out of what the panel loads to apply a theme.
 */
export const themeSpec = {
  themes,
  pairs,
  derivations,
  meanings,
  consolePairs,
  translucentTokens,
  bundledFonts,
  protectedPalettes,
  patterns,
} as unknown as ThemeSpec;

/** The default Racksail theme. */
export const defaultTheme: Theme = builtinTheme("racksail");

/** A built-in theme by id: racksail, high-contrast or compact. */
export function builtinTheme(id: string): Theme {
  const theme = themeSpec.themes.find((t) => t.id === id);
  if (!theme) {
    throw new Error(`there is no built-in theme called ${id}`);
  }
  return structuredClone(theme);
}

/** The built-in themes, the default first. */
export function builtinThemes(): Theme[] {
  return themeSpec.themes.map((t) => structuredClone(t));
}
