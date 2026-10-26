import type { ComponentType } from "react";

// The module's entry imports this file alone, lazily, so the list of files
// each part needs is here rather than in what the shell loads before it
// renders.

/** The module's screens and settings pages, which load together. */
export const parts = () => import("./parts");

/** Loads its home card on its own, with the words of its screens. */
export async function businessCard(): Promise<ComponentType> {
  const [card, words] = await Promise.all([import("./cards/business"), import("./words")]);
  return words.withScreenWords(card.default, { panel: false });
}

/**
 * Loads its tab on accounts on its own, with the words of its screens and
 * the panel's, for the change dialogs and values it shows.
 */
export async function accountTab() {
  const [tab, words] = await Promise.all([import("./tabs/account"), import("./words")]);
  return words.withScreenWords(tab.default, { panel: true });
}
