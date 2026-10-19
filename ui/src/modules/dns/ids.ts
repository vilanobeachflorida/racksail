import { messageIds } from "@/lib/messages";
import type entry from "./messages/en.json";
import type screens from "./messages/screens/en.json";

/**
 * The module's message ids. Its entry catalog, messages/en.json, loads
 * with the shell, so it holds only what the shell shows before a screen of
 * the module opens: names, the rail, commands, the home card, the inbox
 * and errors. The screens' words are in messages/screens/, which loads
 * with the first of them, so the panel's first screen stays in its budget.
 */
export const m = messageIds<typeof entry & typeof screens>();

/** The ids of the entry catalog alone, for what shows before the screens' words load. */
export const first = messageIds<typeof entry>();
