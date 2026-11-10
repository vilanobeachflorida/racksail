import { messageIds } from "@/lib/messages";
import type messages from "./messages/en.json";
import type rest from "./messages/rest/en.json";
import type screens from "./screens/messages/en.json";

/**
 * The module's messages that load with the shell: its name and entries,
 * and those that load with its rest, such as its commands and errors.
 */
export const m = messageIds<typeof messages & typeof rest>();

/** The mail screens' messages, which load with them. */
export const t = messageIds<typeof screens>();
