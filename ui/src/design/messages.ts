import type catalog from "@/app/messages/en.json";
import { messageIds } from "@/lib/messages";

const m = messageIds<typeof catalog>();

/** The design system's own words, in the shell's catalog. */
export const designMessages = {
  close: m("design.close"),
  cancel: m("design.cancel"),
  typeToConfirm: m("design.typeToConfirm"),
  details: m("design.details"),
  retry: m("design.retry"),
  notifications: m("design.notifications"),
  notificationsLabel: m("design.notificationsLabel"),
  keyName: m("app.key.name"),
};
