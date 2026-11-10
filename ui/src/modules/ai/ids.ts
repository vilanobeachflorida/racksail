import { messageIds } from "@/lib/messages";
import type messages from "./messages/en.json";
import type screenMessages from "./screens/messages/en.json";

/**
 * The module's message ids, checked against its English catalogs: the one
 * the shell loads, and the screens' own, which the dock and the screens
 * load.
 */
export const m = messageIds<typeof messages & typeof screenMessages>();
