import { messageIds } from "@/lib/messages";
import type messages from "./messages/en.json";

/** The builder's message descriptors, checked against its catalog. */
export const m = messageIds<typeof messages>();
