import { Library, PackageCheck, Palette, Plus, Puzzle, Store } from "lucide-react";
import { messageIds } from "@/lib/messages";
import { defineRest } from "../types";
import type entry from "./messages/en.json";
import type messages from "./messages/rest/en.json";

const m = messageIds<typeof entry & typeof messages>();

const installed = (id: string) => `/marketplace/installed/${encodeURIComponent(id)}`;

export default defineRest({
  description: m("marketplace.description"),
  icon: Store,
  settings: [
    {
      id: "catalogs",
      title: m("marketplace.settings.catalogs.title"),
      description: m("marketplace.settings.catalogs.description"),
      page: () => import("./screens/catalogs"),
      permission: "core.catalog.read",
    },
  ],
  commands: [
    {
      id: "browse",
      label: m("marketplace.command.browse"),
      icon: Store,
      keywords: ["catalog", "store", "apps", "install", "recipes"],
      run: ({ navigate }) => navigate("/marketplace"),
    },
    {
      id: "apps",
      label: m("marketplace.command.apps"),
      icon: Plus,
      keywords: ["wordpress", "nextcloud", "application", "one-click"],
      permission: "core.installation.create",
      start: true,
      run: ({ navigate }) => navigate("/marketplace?kind=app"),
    },
    {
      id: "addons",
      label: m("marketplace.command.addons"),
      icon: Puzzle,
      keywords: ["plugin", "extension", "integration", "sign-in"],
      run: ({ navigate }) => navigate("/marketplace?kind=addon"),
    },
    {
      id: "themes",
      label: m("marketplace.command.themes"),
      icon: Palette,
      keywords: ["look", "colors", "branding", "appearance"],
      permission: "core.theme.update",
      run: ({ navigate }) => navigate("/marketplace?kind=theme"),
    },
    {
      id: "installed",
      label: m("marketplace.command.installed"),
      icon: PackageCheck,
      keywords: ["upgrades", "updates", "uninstall"],
      run: ({ navigate }) => navigate("/marketplace/installed"),
    },
    {
      id: "add-catalog",
      label: m("marketplace.command.addCatalog"),
      icon: Library,
      keywords: ["third-party", "source", "repository", "key"],
      permission: "core.catalog.create",
      start: true,
      run: ({ navigate }) => navigate("/marketplace/catalogs?new=1"),
    },
  ],
  tabs: [
    {
      id: "apps",
      kinds: ["core.account"],
      title: m("marketplace.tabs.apps"),
      tab: () => import("./tabs/account-apps"),
      order: 30,
      permission: "core.installation.read",
    },
    {
      id: "items",
      kinds: ["core.catalog"],
      title: m("marketplace.tabs.items"),
      tab: () => import("./tabs/catalog-items"),
      order: 10,
    },
  ],
  resourceCommands: [
    {
      id: "open-installation",
      kinds: ["core.installation", "core.server_installation"],
      label: m("marketplace.command.openInstallation"),
      icon: PackageCheck,
      keywords: ["upgrade", "uninstall", "health"],
      run: ({ navigate, resource }) => navigate(installed(resource.id)),
    },
    {
      id: "browse-catalog",
      kinds: ["core.catalog"],
      label: m("marketplace.command.browseCatalog"),
      icon: Store,
      run: ({ navigate, resource }) =>
        navigate(`/marketplace?catalog=${encodeURIComponent(resource.id)}`),
    },
  ],
  inbox: [
    {
      codes: ["upgrade_available", "revision_available", "item_broken", "item_unmaintained"],
      actions: (item) =>
        item.subject
          ? [
              {
                id: "open",
                label: m("marketplace.inbox.open"),
                run: ({ navigate, item: it }) => navigate(installed(it.subject ?? "")),
              },
            ]
          : [],
    },
    {
      codes: ["catalog_unreachable"],
      actions: () => [
        {
          id: "catalogs",
          label: m("marketplace.inbox.catalogs"),
          permission: "core.catalog.read",
          run: ({ navigate }) => navigate("/marketplace/catalogs"),
        },
      ],
    },
  ],
  assistantHints: [
    {
      id: "module",
      description: m("marketplace.hint.module"),
      examples: [m("marketplace.hint.module.example1"), m("marketplace.hint.module.example2")],
    },
    {
      id: "catalog",
      kind: "core.catalog",
      description: m("marketplace.hint.catalog"),
      examples: [m("marketplace.hint.catalog.example1")],
      permission: "core.catalog.read",
    },
    {
      id: "installation",
      kind: "core.installation",
      description: m("marketplace.hint.installation"),
      examples: [
        m("marketplace.hint.installation.example1"),
        m("marketplace.hint.installation.example2"),
      ],
    },
    {
      id: "server-installation",
      kind: "core.server_installation",
      description: m("marketplace.hint.installation"),
      examples: [
        m("marketplace.hint.installation.example1"),
        m("marketplace.hint.installation.example2"),
      ],
    },
  ],
});
