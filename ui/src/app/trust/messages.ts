import { messageIds } from "@/lib/messages";
import type catalog from "./messages/en.json";

/** The words for trusting the server's certificate, which the sign-in screen loads when asked. */
export const m = messageIds<typeof catalog>();
