import { messageIds } from "@/lib/messages";
import type messages from "./messages/en.json";
import type screens from "./screens/messages/en.json";

/**
 * The module's messages, by id, checked against its English catalogs: its
 * entry's, which the shell loads before it renders, and its screens' own,
 * which FilesMessages loads with the first of them.
 */
export const m = messageIds<typeof messages & typeof screens>();
