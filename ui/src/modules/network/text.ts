import { messageIds } from "@/lib/messages";
import type messages from "./messages/en.json";
import type screens from "./screens/messages/en.json";

/**
 * Descriptors of the module's messages, whose ids type checking holds to
 * its catalogs: the one the shell loads, and the screens' own, which only
 * what withNetworkMessages wraps can show.
 */
export const m = messageIds<typeof messages & typeof screens>();
