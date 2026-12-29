import type { LucideIcon } from "lucide-react";
import type { ComponentType } from "react";
import type { MessageDescriptor } from "react-intl";
import type { Schemas } from "@/lib/api/client";
import type { ModuleId } from "./registry";

/** A component loaded the first time it's shown. */
export type LazyComponent<Props = object> = () => Promise<{ default: ComponentType<Props> }>;

/**
 * A page of the module's in the sidebar, which lists them under a row for
 * the module. The row has the label and icon of the entry at "/", and
 * ui/src/app/nav.ts says under which heading it is.
 */
export interface NavEntry {
  /** Unique within the module. */
  readonly id: string;
  readonly label: MessageDescriptor;
  readonly icon: LucideIcon;
  /** A path under the module's base path, such as "/" or "/sites". */
  readonly to: string;
  /**
   * A module's entries are sorted by order, then by label.
   */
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
  /**
   * Whether it starts something new, such as a site, a mailbox or a
   * migration, rather than going to a screen or changing a setting. The
   * home screen's quick actions offer these, a module's first ones first.
   */
  readonly start?: boolean;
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
/**
 * What a question asks the assistant to do, which decides the model the
 * assistant's routing picks for it, such as automations for drafting a
 * workflow.
 */
export type AssistantJob = NonNullable<Schemas["AiNewMessage"]["job"]>;

export interface AssistantPanelProps {
  /** A question asked in the command bar, to answer first. */
  readonly question?: string;
  /** Changes whenever a new question is asked, even the same one again. */
  readonly questionId?: number;
  /** What the question asks the assistant to do; a command when left out. */
  readonly job?: AssistantJob;
  /**
   * What the question is about, copied from the panel rather than written by
   * the person, such as log lines, which the assistant reads as data.
   */
  readonly excerpt?: string;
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
 * What the shell needs of a module to show the first screen: its name, its
 * entries in the sidebar, its screens, so the router can open any of them
 * from a link, and its home cards. Everything else it adds is in its rest,
 * which loads once the first screen has shown, or as soon as something
 * needs it, such as the command bar opening. The module's entry file,
 * ui/src/modules/<id>/index.ts, declares this; its rest is in rest.ts
 * beside it.
 */
export interface ModuleStart {
  /** The module's id, as in its manifest. */
  readonly id: ModuleId;
  readonly name: MessageDescriptor;
  readonly nav?: readonly NavEntry[];
  readonly routes?: readonly ModuleRoute[];
  readonly homeCards?: readonly HomeCard[];
  /** Only the assistant module has this; its dock can show on the first screen. */
  readonly assistant?: AssistantContribution;
  /** Loads the rest of the module: () => import("./rest"). */
  readonly rest: () => Promise<{ default: ModuleRest }>;
}

/** The rest of what a module adds, which its rest.ts declares with defineRest. */
export interface ModuleRest {
  readonly description: MessageDescriptor;
  readonly icon: LucideIcon;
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
  /**
   * Only the assistant module has these: the slash commands the command bar
   * offers while the assistant is on, beside any its entry names.
   */
  readonly slashCommands?: readonly SlashCommand[];
}

/**
 * Everything a module adds to the panel in one entry, without a rest. The
 * shell still takes such an entry, but loads all of it, with all of its
 * messages, before the first screen.
 */
export interface ModuleUI extends Omit<ModuleStart, "rest">, ModuleRest {}

/** A module's entry: its start with a rest, or everything at once. */
export type ModuleEntry = ModuleStart | ModuleUI;

/**
 * A module as the shell has it: what its entry declares, and its rest once
 * that has loaded. Until then, a module whose entry has a rest has only its
 * start.
 */
export interface ShellModule extends Omit<ModuleUI, "description" | "icon"> {
  readonly description?: MessageDescriptor;
  readonly icon?: LucideIcon;
  /** False while its rest is still to load; everything is there otherwise. */
  readonly ready?: boolean;
}

/** Whether an entry keeps the rest of its module apart. */
export function hasRest(entry: ModuleEntry): entry is ModuleStart {
  return "rest" in entry;
}

/**
 * Declares a module's entry: its start, with a rest that loads after the
 * first screen, or everything at once. It only exists for type checking.
 */
export function defineModule(module: ModuleStart): ModuleStart;
export function defineModule(module: ModuleUI): ModuleUI;
export function defineModule(module: ModuleEntry): ModuleEntry {
  return module;
}

/** Declares the rest of a module, in its rest.ts. It only exists for type checking. */
export function defineRest(rest: ModuleRest): ModuleRest {
  return rest;
}
