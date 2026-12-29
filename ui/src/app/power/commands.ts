import { type LucideIcon, Power, RotateCcw } from "lucide-react";
import type { MessageDescriptor } from "react-intl";
import { messages } from "../messages";

/** What restarts the server or turns it off, as the panel's actions name it. */
export type PowerAction = "restart" | "shut_down";

/** The settings page that does both, which ?action= asks for one of them. */
export const powerPath = "/settings/power";

/** Restarting the server and turning it off, with what each needs. */
export const powerCommands: readonly {
  action: PowerAction;
  label: MessageDescriptor;
  icon: LucideIcon;
  permission: string;
}[] = [
  {
    action: "restart",
    label: messages.powerRestart,
    icon: RotateCcw,
    permission: "core.server.restart",
  },
  {
    action: "shut_down",
    label: messages.powerShutDown,
    icon: Power,
    permission: "core.server.shut_down",
  },
];
