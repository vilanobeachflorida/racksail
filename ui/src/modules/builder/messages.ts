import { messageIds } from "@/lib/messages";
import type messages from "./messages/en.json";
import type rest from "./messages/rest/en.json";
import type screenMessages from "./screens/messages/en.json";

/**
 * The builder's message descriptors, checked against its English catalogs:
 * the entry's and the rest's, which the shell loads, and its screens' own,
 * which they load.
 */
export const m = messageIds<typeof messages & typeof rest & typeof screenMessages>();
