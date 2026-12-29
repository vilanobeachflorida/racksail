import {
  Bell,
  Blocks,
  FileKey,
  type LucideIcon,
  Paintbrush,
  Palette,
  Power,
  RefreshCw,
  ScrollText,
  SlidersHorizontal,
  Usb,
} from "lucide-react";
import type { MessageDescriptor } from "react-intl";
import type { PanelSession } from "@/lib/api/session";
import { messages } from "../messages";
import { powerPath } from "../power/commands";
import { generalMessages, panelMessages } from "../screens/messages";

/** One of the panel's own settings pages. */
export interface OwnSettingsPage {
  to: string;
  title: MessageDescriptor;
  /** What the settings index says it's for; appearance's says where it's kept, by `kept`. */
  teaser: MessageDescriptor;
  icon: LucideIcon;
  /** The settings index's group it's in: the panel's or the server's. */
  group: "panel" | "server";
  /** What the person needs to see it; nothing for what everyone has. */
  permission?: string;
  /** Whether only a server that runs from a USB stick has it. */
  onStick?: boolean;
  /** Words people may type for it in the command bar besides its title. */
  keywords: readonly string[];
}

/**
 * The panel's own settings pages, in the order the settings index lists
 * them. The command bar offers the same ones, so a page here can be
 * reached from both.
 */
export const ownSettingsPages: readonly OwnSettingsPage[] = [
  {
    to: "/settings/general",
    title: messages.generalTitle,
    teaser: generalMessages.teaser,
    icon: SlidersHorizontal,
    group: "panel",
    keywords: ["language", "time zone", "clock", "shortcuts"],
  },
  {
    to: "/settings/appearance",
    title: messages.appearanceTitle,
    teaser: panelMessages.appearanceDescription,
    icon: Palette,
    group: "panel",
    keywords: ["theme", "density", "text size", "motion"],
  },
  {
    to: "/settings/appearance/theme",
    title: messages.themeEditorTitle,
    teaser: panelMessages.themeEditorTeaser,
    icon: Paintbrush,
    group: "panel",
    keywords: ["colors", "type", "shape", "brand"],
  },
  {
    to: "/settings/notifications",
    title: messages.notifyTitle,
    teaser: panelMessages.notifyTeaser,
    icon: Bell,
    group: "panel",
    keywords: ["alerts", "channels", "email", "mail relay", "webhooks", "quiet hours"],
  },
  {
    to: "/settings/modules",
    title: messages.modulesTitle,
    teaser: panelMessages.modulesTeaser,
    icon: Blocks,
    group: "server",
    permission: "core.module.read",
    keywords: ["turn on", "turn off", "features", "profiles"],
  },
  {
    to: "/settings/rules",
    title: messages.rulesTitle,
    teaser: panelMessages.rulesTeaser,
    icon: ScrollText,
    group: "server",
    permission: "core.policy.read",
    keywords: ["policies", "cel", "hooks", "safe mode"],
  },
  {
    to: "/settings/updates",
    title: messages.updatesTitle,
    teaser: panelMessages.updatesTeaser,
    icon: RefreshCw,
    group: "server",
    permission: "core.update_settings.read",
    keywords: ["upgrade", "release channel", "debian", "packages"],
  },
  {
    to: "/settings/certificates",
    title: messages.certificatesTitle,
    teaser: panelMessages.certificatesTeaser,
    icon: FileKey,
    group: "server",
    permission: "core.certificate.read",
    keywords: ["tls", "ssl", "https", "acme", "renew", "warning", "not secure", "trust"],
  },
  {
    to: "/settings/usb-stick",
    title: messages.usbStickTitle,
    teaser: panelMessages.usbStickTeaser,
    icon: Usb,
    group: "server",
    permission: "core.usb_stick.read",
    onStick: true,
    keywords: ["flash drive", "boot", "data pool", "login"],
  },
  {
    to: powerPath,
    title: messages.powerTitle,
    teaser: panelMessages.powerTeaser,
    icon: Power,
    group: "server",
    permission: "core.server.read",
    keywords: ["reboot", "power off", "turn off", "uptime"],
  },
];

/** The pages of the server the person is signed in to, which they may see. */
export function ownPagesFor(
  session: PanelSession | null,
  allowed: (permission: string | undefined) => boolean,
): OwnSettingsPage[] {
  return ownSettingsPages.filter(
    (p) => allowed(p.permission) && (!p.onStick || session?.usbStick !== undefined),
  );
}
