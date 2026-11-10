import { ShieldCheck } from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineRest } from "../types";
import type entry from "./messages/en.json";
import type messages from "./messages/rest/en.json";

const m = messageIds<typeof entry & typeof messages>();

export default defineRest({
  description: m("security.description"),
  icon: ShieldCheck,
});
