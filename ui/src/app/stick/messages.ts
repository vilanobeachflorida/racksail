import { messageIds } from "@/lib/messages";
import type catalog from "./messages/en.json";

/** The words for a server that runs from a USB stick, which no other server loads. */
export const m = messageIds<typeof catalog>();
