import { messageIds } from "@/lib/messages";
import { defineModule } from "../types";
import type messages from "./messages/en.json";

const m = messageIds<typeof messages>();

export default defineModule({
  id: "automations",
  name: m("automations.name"),
  rest: () => import("./rest"),
});
