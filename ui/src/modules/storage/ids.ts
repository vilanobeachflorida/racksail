import { messageIds } from "@/lib/messages";
import type messages from "./messages/en.json";

/** The storage module's message ids, checked against its catalog. */
export const m = messageIds<typeof messages>();
