import { messageIds } from "@/lib/messages";
import type messages from "./messages/en.json";
import type screens from "./messages/screens/en.json";

/**
 * Descriptors of the module's messages, by id, which type checking holds
 * to its catalogs: the one that loads with the shell and the screens' one.
 */
export const m = messageIds<typeof messages & typeof screens>();
