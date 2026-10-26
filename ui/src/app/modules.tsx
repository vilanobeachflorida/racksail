import { createContext, type ReactNode, useCallback, useContext, useMemo } from "react";
import type { IntlShape, MessageDescriptor } from "react-intl";
import type { ModuleState } from "@/lib/api/session";
import type { ModuleId } from "@/modules/registry";
import type {
  AssistantHintView,
  CommandAction,
  DetailTab,
  HomeCard,
  InboxItemAction,
  InboxItemView,
  ModuleUI,
  NavEntry,
  ResourceCommand,
  SettingsPageId,
  SettingsSection,
} from "@/modules/types";

export type { ModuleState };

interface ModulesValue {
  modules: readonly ModuleUI[];
  /** Module states, or null while the panel doesn't report them. */
  states: Partial<Record<ModuleId, ModuleState>> | null;
  can: (permission: string) => boolean;
}

const allowAll = () => true;

const ModulesContext = createContext<ModulesValue>({ modules: [], states: null, can: allowAll });

export interface ModulesProviderProps {
  modules: readonly ModuleUI[];
  /**
   * Which modules are on. Without it every module counts as on, as in
   * development before the panel reports states.
   */
  states?: Partial<Record<ModuleId, ModuleState>> | null;
  /** Whether the signed-in person has a permission; everything is allowed without it. */
  can?: (permission: string) => boolean;
  children: ReactNode;
}

/** Makes the loaded modules, their states and the person's permissions available to the shell. */
export function ModulesProvider({
  modules,
  states = null,
  can = allowAll,
  children,
}: ModulesProviderProps) {
  const value = useMemo(() => ({ modules, states, can }), [modules, states, can]);
  return <ModulesContext value={value}>{children}</ModulesContext>;
}

/** Whether a module is visible: on, or active because something uses it. */
export function isOn(states: ModulesValue["states"], id: ModuleId): boolean {
  if (states === null) {
    return true;
  }
  const state = states[id];
  return state === "on" || state === "active";
}

/** Module states, or null while the panel doesn't report them. */
export function useModuleStates(): ModulesValue["states"] {
  return useContext(ModulesContext).states;
}

/** The modules whose entries the shell loaded, whatever their state. */
export function useModules(): readonly ModuleUI[] {
  return useContext(ModulesContext).modules;
}

/** The modules that are on, which are the ones the shell shows. */
export function useActiveModules(): readonly ModuleUI[] {
  const { modules, states } = useContext(ModulesContext);
  return useMemo(() => modules.filter((m) => isOn(states, m.id)), [modules, states]);
}

/** Checks the signed-in person's permissions; entries without a permission are always allowed. */
export function usePermission(): (permission: string | undefined) => boolean {
  const { can } = useContext(ModulesContext);
  // The same function while the person's permissions stay, so what is
  // worked out from it keeps between renders.
  return useCallback(
    (permission: string | undefined) => permission === undefined || can(permission),
    [can],
  );
}

/** The path of a module's screen, from a path relative to the module. */
export function modulePath(module: Pick<ModuleUI, "id">, to: string): string {
  const rest = to.replace(/^\/+/, "");
  return rest === "" ? `/${module.id}` : `/${module.id}/${rest}`;
}

export interface ResolvedNavEntry extends NavEntry {
  readonly module: ModuleUI;
  /** The full path the entry links to. */
  readonly href: string;
}

function byOrderThenLabel<T extends { order?: number }>(
  intl: IntlShape,
  label: (item: T) => MessageDescriptor,
) {
  return (a: T, b: T) =>
    (a.order ?? 0) - (b.order ?? 0) ||
    intl.formatMessage(label(a)).localeCompare(intl.formatMessage(label(b)), intl.locale);
}

type Allowed = (permission: string | undefined) => boolean;

/** The icon-rail entries of all modules, sorted by order, then label. */
export function navEntries(
  modules: readonly ModuleUI[],
  intl: IntlShape,
  allowed: Allowed = () => true,
): ResolvedNavEntry[] {
  return modules
    .flatMap((module) =>
      (module.nav ?? [])
        .filter((entry) => allowed(entry.permission))
        .map((entry) => ({ ...entry, module, href: modulePath(module, entry.to) })),
    )
    .sort(byOrderThenLabel<ResolvedNavEntry>(intl, (e) => e.label));
}

export interface ResolvedHomeCard extends HomeCard {
  readonly module: ModuleUI;
  /** Unique across modules. */
  readonly key: string;
}

/** The home cards of all modules, sorted by order, then title. */
export function homeCards(
  modules: readonly ModuleUI[],
  intl: IntlShape,
  allowed: Allowed = () => true,
): ResolvedHomeCard[] {
  return modules
    .flatMap((module) =>
      (module.homeCards ?? [])
        .filter((card) => allowed(card.permission))
        .map((card) => ({ ...card, module, key: `${module.id}.${card.id}` })),
    )
    .sort(byOrderThenLabel<ResolvedHomeCard>(intl, (c) => c.title));
}

export interface ResolvedCommand extends CommandAction {
  readonly module: ModuleUI;
  readonly key: string;
}

/** The command-bar actions of all modules the person may run. */
export function moduleCommands(
  modules: readonly ModuleUI[],
  allowed: Allowed = () => true,
): ResolvedCommand[] {
  return modules.flatMap((module) =>
    (module.commands ?? [])
      .filter((c) => allowed(c.permission))
      .map((c) => ({ ...c, module, key: `${module.id}.${c.id}` })),
  );
}

/** Whether what is added to some kinds' resources, or "*" for every kind's, is added to a kind's. */
function forKind(kinds: readonly string[], kind: string): boolean {
  return kinds.includes("*") || kinds.includes(kind);
}

export interface ResolvedDetailTab extends DetailTab {
  readonly module: ModuleUI;
  /** Unique across modules. */
  readonly key: string;
}

/** The tabs modules add to a kind's detail screens, sorted by order, then title. */
export function detailTabs(
  modules: readonly ModuleUI[],
  kind: string,
  intl: IntlShape,
  allowed: Allowed = () => true,
): ResolvedDetailTab[] {
  return modules
    .flatMap((module) =>
      (module.tabs ?? [])
        .filter((tab) => forKind(tab.kinds, kind) && allowed(tab.permission))
        .map((tab) => ({ ...tab, module, key: `${module.id}.${tab.id}` })),
    )
    .sort(byOrderThenLabel<ResolvedDetailTab>(intl, (t) => t.title));
}

export interface ResolvedInboxAction extends InboxItemAction {
  readonly module: ModuleUI;
  /** Unique among an item's actions. */
  readonly key: string;
}

/** The actions modules add to an inbox item, after the panel's own, in the order of the modules. */
export function inboxActions(
  modules: readonly ModuleUI[],
  item: InboxItemView,
  allowed: Allowed = () => true,
): ResolvedInboxAction[] {
  return modules.flatMap((module) =>
    (module.inbox ?? [])
      .filter((p) => {
        const source = p.source ?? module.id;
        return (
          (source === "*" || source === item.source) &&
          (p.codes.includes("*") || p.codes.includes(item.code))
        );
      })
      .flatMap((p) => p.actions(item))
      .filter((a) => allowed(a.permission))
      .map((a) => ({ ...a, module, key: `${module.id}.${a.id}` })),
  );
}

export interface ResolvedSettingsSection extends SettingsSection {
  readonly module: ModuleUI;
  /** Unique across modules. */
  readonly key: string;
}

/** The sections modules add to a settings page, sorted by order, then title. */
export function settingsSections(
  modules: readonly ModuleUI[],
  page: SettingsPageId,
  intl: IntlShape,
  allowed: Allowed = () => true,
): ResolvedSettingsSection[] {
  return modules
    .flatMap((module) =>
      (module.settingsSections ?? [])
        .filter((s) => s.page === page && allowed(s.permission))
        .map((s) => ({ ...s, module, key: `${module.id}.${s.id}` })),
    )
    .sort(byOrderThenLabel<ResolvedSettingsSection>(intl, (s) => s.title));
}

export interface ResolvedResourceCommand extends ResourceCommand {
  readonly module: ModuleUI;
  /** Unique across modules. */
  readonly key: string;
}

/** The command-bar actions modules add for a kind's resources. */
export function resourceCommands(
  modules: readonly ModuleUI[],
  kind: string,
  allowed: Allowed = () => true,
): ResolvedResourceCommand[] {
  return modules.flatMap((module) =>
    (module.resourceCommands ?? [])
      .filter((c) => forKind(c.kinds, kind) && allowed(c.permission))
      .map((c) => ({ ...c, module, key: `${module.id}.${c.id}` })),
  );
}

/** What hints are wanted for: the kinds on screen, and the modules whose screens it is. */
export interface HintScope {
  readonly kinds?: readonly string[];
  readonly modules?: readonly string[];
}

/**
 * The hints modules give about what is on screen: those about its kinds,
 * whichever module gives them, and those about the modules whose screens
 * it is. Hints about one of a kind's actions come after the kind's own.
 */
export function assistantHints(
  modules: readonly ModuleUI[],
  scope: HintScope,
  allowed: Allowed = () => true,
): AssistantHintView[] {
  const kinds = scope.kinds ?? [];
  const screens = scope.modules ?? [];
  const hints = modules.flatMap((module) =>
    (module.assistantHints ?? [])
      .filter(
        (h) =>
          (h.kind ? kinds.includes(h.kind) : screens.includes(module.id)) && allowed(h.permission),
      )
      .map((h) => ({
        ...h,
        examples: h.examples ?? [],
        module: module.id,
        key: `${module.id}.${h.id}`,
      })),
  );
  return hints.sort((a, b) => Number(Boolean(a.action)) - Number(Boolean(b.action)));
}
