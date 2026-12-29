import { type ClassValue, clsx } from "clsx";
import { extendTailwindMerge } from "tailwind-merge";

/**
 * Pairs list items with React keys made from their content. Items that
 * look the same get a count after their key, so lists from the server,
 * which have no ids of their own, still render each item once.
 */
export function withKeys<T>(items: readonly T[], key: (item: T) => string): [string, T][] {
  const seen = new Map<string, number>();
  return items.map((item) => {
    const k = key(item);
    const n = (seen.get(k) ?? 0) + 1;
    seen.set(k, n);
    return [n > 1 ? `${k}#${n}` : k, item];
  });
}

/** Merges classes with the theme's own steps among Tailwind's, as globals.css names them. */
const merge = extendTailwindMerge({
  extend: {
    theme: {
      spacing: [
        "control-sm",
        "control-md",
        "control-lg",
        "row",
        "cell-x",
        "cell-y",
        "stack",
        "card",
      ],
    },
  },
});

/** Joins class names, letting a later Tailwind class override an earlier one. */
export function cn(...inputs: ClassValue[]): string {
  return merge(clsx(inputs));
}

/**
 * Text written for people from a name that has none in the catalogs, such
 * as a path segment or an action: mail-domains becomes "Mail domains",
 * turn_on "Turn on".
 */
export function sentence(text: string): string {
  const words = text.replace(/[-_]+/g, " ").trim();
  return words.charAt(0).toUpperCase() + words.slice(1);
}
