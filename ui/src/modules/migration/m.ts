import { messageIds } from "@/lib/messages";
import type messages from "./messages/en.json";
import type screens from "./screens/messages/en.json";

/**
 * The module's message descriptors, checked against both its catalogs:
 * the one the shell loads, and the screens' own, which loads with them.
 */
export const m = messageIds<typeof messages & typeof screens>();
