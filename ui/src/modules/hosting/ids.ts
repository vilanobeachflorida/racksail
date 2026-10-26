import { messageIds } from "@/lib/messages";
import type shell from "./messages/en.json";
import type screens from "./messages/screens/en.json";

/**
 * The ids of the module's words for its screens, cards, tabs and settings
 * pages: those that load with the shell, in messages/en.json, and those
 * that load with the screens, in messages/screens/en.json. The module's
 * entry file names only the shell's.
 */
export const m = messageIds<typeof shell & typeof screens>();
