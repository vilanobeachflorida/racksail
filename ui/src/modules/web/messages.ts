import { messageIds } from "@/lib/messages";
import type messages from "./messages/en.json";

/** The module's message descriptors, checked against its English catalog. */
export const m = messageIds<typeof messages>();
