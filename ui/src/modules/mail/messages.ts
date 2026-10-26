import { messageIds } from "@/lib/messages";
import type messages from "./messages/en.json";
import type screens from "./screens/messages/en.json";

/** The module's messages that load with the shell: its name, entries and errors. */
export const m = messageIds<typeof messages>();

/** The mail screens' messages, which load with them. */
export const t = messageIds<typeof screens>();
