import type { LucideIcon } from "lucide-react";
import type { ComponentType } from "react";
import type { MessageDescriptor } from "react-intl";
import type { Schemas } from "@/lib/api/client";
import type { ModuleId } from "./registry";

/** A component loaded the first time it's shown. */
export type LazyComponent<Props = object> = () => Promise<{ default: ComponentType<Props> }>;

/** An entry in the icon rail. */
export interface NavEntry {
  /** Unique within the module. */
  readonly id: string;
  readonly label: MessageDescriptor;
  readonly icon: LucideIcon;
  /** A path under the module's base path, such as "/" or "/sites". */
  readonly to: string;
  /** Entries are sorted by order, then by label. */
  readonly order?: number;
  /** A permission the user needs to see the entry. */
  readonly permission?: string;
}

/** A screen of the module, mounted under /<module id>. */
export interface ModuleRoute {
  /**
   * The path relative to the module's base path, in TanStack Router syntax:
   * "/" for the module's first screen, "/sites/$siteId" for a screen with a
   * parameter.
   */
  readonly path: string;
  /** The page title, shown in the browser tab. */
  readonly title: MessageDescriptor;
  readonly screen: LazyComponent;
}

/** A card the home screen can show. */
export interface HomeCard {
  /** Unique within the module. */
  readonly id: string;
  readonly title: MessageDescriptor;
  readonly card: LazyComponent;
  /** How many columns of the home grid the card spans. */
  readonly size?: "small" | "medium" | "large";
  readonly order?: number;
  readonly permission?: string;
}

/** A page under Settings, mounted at /settings/<module id>/<page id>. */
export interface SettingsPage {
  /** Unique within the module; part of the page's path. */
  readonly id: string;
  readonly title: MessageDescriptor;
  readonly description?: MessageDescriptor;
  readonly page: LazyComponent;
  readonly permission?: string;
}

/** What a command-bar action can do when it runs. */
export interface CommandContext {
  /** Goes to a path in the panel. */
  readonly navigate: (to: string) => void;
}

/** An action in the command bar. */
export interface CommandAction {
  /** Unique within the module. */
  readonly id: string;
  readonly label: MessageDescriptor;
  readonly icon?: LucideIcon;
  /** More words the command bar matches, in English; translations add their own. */
  readonly keywords?: readonly string[];
  /** A keyboard shortcut, such as "mod+shift+s". */
  readonly shortcut?: string;
  readonly permission?: string;
  readonly run: (context: CommandContext) => void | Promise<void>;
}

/** A resource as the API answers with it. */
export type ResourceView = Schemas["Resource"];

/** The resource a tab or a command is about, and its kind. */
export interface ResourceContext {
  /** The resource's kind, such as "web.site". */
  readonly kind: string;
  readonly resource: ResourceView;
}

/**
 * A tab a module adds to the detail screen of a kind's resources: its own
 * kinds' or another module's, such as a Files tab on every site. The
 * generic screens show it after their own tabs, and a module's own detail
 * screen does the same with useDetailTabs and DetailTabContent.
 */
export interface DetailTab {
  /** Unique within the module. */
  readonly id: string;
  /** The kinds whose resources get the tab, such as "web.site", or "*" for every kind. */
  readonly kinds: readonly string[];
  readonly title: MessageDescriptor;
  readonly tab: LazyComponent<ResourceContext>;
  /** Tabs are sorted by order, then by title. */
  readonly order?: number;
  readonly permission?: string;
}

/** An item of the attention inbox, as the API answers with it. */
export type InboxItemView = Schemas["InboxItem"];

/** What an inbox action can do when it runs. */
export interface InboxActionContext extends CommandContext {
  readonly item: InboxItemView;
}

/** An action an inbox item offers after the panel's own. */
export interface InboxItemAction {
  /** Unique among the actions an item gets from the module. */
  readonly id: string;
  readonly label: MessageDescriptor;
  /** Values for the label's message, such as a disk's name. */
  readonly values?: Readonly<Record<string, string | number>>;
  readonly icon?: LucideIcon;
  readonly permission?: string;
  readonly run: (context: InboxActionContext) => void | Promise<void>;
}

/**
 * What a module adds to items of the attention inbox, which the panel and
 * modules' InboxProvider find: actions that act on an item where it is,
 * such as running a failed backup again or opening the disk that is
 * failing. A module adds to its own items, or to those of another source.
 */
export interface InboxItemProvider {
  /** The source of the items: a module's id, "core" for the panel's own, or "*" for every source. The module's own items when left out. */
  readonly source?: ModuleId | "core" | "*";
  /** The items' codes, as their source sets them, such as "run_failed", or "*" for every code. */
  readonly codes: readonly string[];
  /** The actions an item offers; none leaves it as it is. */
  readonly actions: (item: InboxItemView) => readonly InboxItemAction[];
}

/** The panel's own settings pages, which modules can add sections to. */
export const panelSettingsPages = [
  "general",
  "appearance",
  "notifications",
  "modules",
  "rules",
  "updates",
] as const;

/** A settings page: one of the panel's own, or a module's as "<module id>/<page id>". */
export type SettingsPageId = (typeof panelSettingsPages)[number] | `${ModuleId}/${string}`;

/**
 * A section a module adds to a settings page, its own, another module's or
 * one of the panel's, such as the mail module's part of the notification
 * settings. Sections come after the page's own content.
 */
export interface SettingsSection {
  /** Unique within the module. */
  readonly id: string;
  readonly page: SettingsPageId;
  readonly title: MessageDescriptor;
  readonly description?: MessageDescriptor;
  readonly section: LazyComponent;
  /** Sections are sorted by order, then by title. */
  readonly order?: number;
  readonly permission?: string;
}

/** What a resource command can do when it runs. */
export interface ResourceCommandContext extends CommandContext, ResourceContext {}

/**
 * An action the command bar offers for the resource on screen, of the
 * module's own kinds or another module's, such as opening a site's files.
 */
export interface ResourceCommand {
  /** Unique within the module. */
  readonly id: string;
  /** The kinds whose resources get the command, such as "web.site", or "*" for every kind. */
  readonly kinds: readonly string[];
  /** The command's words; {name} is the resource's title. */
  readonly label: MessageDescriptor;
  readonly icon?: LucideIcon;
  /** More words the command bar matches, in English; translations add their own. */
  readonly keywords?: readonly string[];
  readonly permission?: string;
  readonly run: (context: ResourceCommandContext) => void | Promise<void>;
}

/**
 * A hint that helps people and the assistant use a module's tools: what a
 * kind or one of its actions is for, with requests people might make, in
 * their language. The server's own hints, modules.HintProvider, describe
 * the tools to the model; these are what the assistant offers to ask.
 */
export interface AssistantHint {
  /** Unique within the module. */
  readonly id: string;
  /** The kind it is about, such as "web.site"; a hint without one is about the module. */
  readonly kind?: string;
  /** One of the kind's actions, such as "deploy". */
  readonly action?: string;
  readonly description: MessageDescriptor;
  /** Requests people might make, such as "Why is this site slow?". */
  readonly examples?: readonly MessageDescriptor[];
  readonly permission?: string;
}

/** A hint as the assistant gets it, with the module it comes from. */
export interface AssistantHintView extends AssistantHint {
  readonly module: ModuleId;
  /** Unique across modules. */
  readonly key: string;
}

/** What the assistant panel gets from the shell. */
export interface AssistantPanelProps {
  /** A question asked in the command bar, to answer first. */
  readonly question?: string;
  /** Changes whenever a new question is asked, even the same one again. */
  readonly questionId?: number;
  /** Closes the dock or the sheet the panel is in. */
  readonly onClose: () => void;
  /** The hints of what is on screen, which the panel offers to ask about. */
  readonly hints?: readonly AssistantHintView[];
}

/**
 * Something a module shows in front of every screen while it is on, such as
 * the network module's countdown to keep a network change, which whoever
 * may keep it has to see wherever they are when it waits. It loads with the
 * shell, after the first screen, so it stays small and shows nothing until
 * it has something to show.
 */
export interface ShellOverlay {
  /** Unique within the module. */
  readonly id: string;
  readonly overlay: LazyComponent;
  readonly permission?: string;
}

/** A slash command the assistant offers in the command bar, such as /explain. */
export interface SlashCommand {
  /** The command without its slash: "explain". */
  readonly name: string;
  readonly description: MessageDescriptor;
}

/**
 * What the assistant module adds to the shell: the panel in the assistant
 * dock and its part of the command bar. The dock only exists while the
 * module is on.
 */
export interface AssistantContribution {
  readonly panel: LazyComponent<AssistantPanelProps>;
  readonly slashCommands?: readonly SlashCommand[];
}

/**
 * Everything a module adds to the panel. The shell reads this from each
 * module's entry file, ui/src/modules/<id>/index.ts; screens, cards and
 * pages load the first time they're shown.
 */
export interface ModuleUI {
  /** The module's id, as in its manifest. */
  readonly id: ModuleId;
  readonly name: MessageDescriptor;
  readonly description: MessageDescriptor;
  readonly icon: LucideIcon;
  readonly nav?: readonly NavEntry[];
  readonly routes?: readonly ModuleRoute[];
  readonly homeCards?: readonly HomeCard[];
  readonly settings?: readonly SettingsPage[];
  readonly commands?: readonly CommandAction[];
  /** Tabs on the detail screens of its own kinds' resources or other modules'. */
  readonly tabs?: readonly DetailTab[];
  /** What it adds to items of the attention inbox. */
  readonly inbox?: readonly InboxItemProvider[];
  /** Sections on settings pages: its own, other modules' or the panel's. */
  readonly settingsSections?: readonly SettingsSection[];
  /** Command-bar actions for the resource on screen. */
  readonly resourceCommands?: readonly ResourceCommand[];
  /** Hints about its kinds and actions, which the assistant offers to ask about. */
  readonly assistantHints?: readonly AssistantHint[];
  /** What it shows in front of every screen while it is on. */
  readonly overlays?: readonly ShellOverlay[];
  /** Only the assistant module has this. */
  readonly assistant?: AssistantContribution;
}

/** Declares a module's UI. It only exists for type checking. */
export function defineModule(module: ModuleUI): ModuleUI {
  return module;
}
