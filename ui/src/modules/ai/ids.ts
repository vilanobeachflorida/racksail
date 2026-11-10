import { messageIds } from "@/lib/messages";
import type messages from "./messages/en.json";
import type restMessages from "./messages/rest/en.json";
import type screenMessages from "./screens/messages/en.json";

/**
 * The module's message ids, checked against its English catalogs: its
 * entry's, which the shell loads before the first screen, its rest's,
 * which loads after it, and the screens' own, which the dock, the home
 * card and the screens load.
 */
export const m = messageIds<typeof messages & typeof restMessages & typeof screenMessages>();
