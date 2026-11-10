import { messageIds } from "@/lib/messages";
import type messages from "./messages/en.json";
import type rest from "./messages/rest/en.json";
import type screens from "./screens/messages/en.json";

/**
 * The module's messages, by id, checked against its English catalogs: the
 * entry's, which the shell loads before it renders, the rest's, which it
 * loads after, and its screens' own, which ClusterMessages loads with the
 * first of them.
 */
export const m = messageIds<typeof messages & typeof rest & typeof screens>();
