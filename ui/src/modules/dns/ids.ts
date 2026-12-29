import { messageIds } from "@/lib/messages";
import type entry from "./messages/en.json";
import type screens from "./messages/screens/en.json";

/**
 * The module's message ids. Its entry catalog, messages/en.json, loads
 * with the shell before it renders, so it holds only what the entry names:
 * the module's name, the sidebar, the routes' titles and the home card's
 * title. Its commands, the inbox's actions and the assistant's hints are in
 * messages/rest/, which loads with the rest of the module after the first
 * screen. The screens' words and the home card's are in messages/screens/,
 * which loads with the first of them, so the panel's first screen stays in
 * its budget. The errors' are in messages/errors/, which only other
 * languages load: the panel's answers explain errors in English themselves.
 */
export const m = messageIds<typeof entry & typeof screens>();

/** The ids of the entry catalog alone, for what shows before the screens' words load. */
export const first = messageIds<typeof entry>();
