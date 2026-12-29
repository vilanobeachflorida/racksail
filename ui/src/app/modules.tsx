import {
  createContext,
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useState,
  useSyncExternalStore,
} from "react";
import { IntlProvider, type IntlShape, type MessageDescriptor, useIntl } from "react-intl";
import { toast } from "@/design/components/ui/toaster";
import type { ModuleState } from "@/lib/api/session";
import { errorMessage } from "@/lib/errors";
import { loadRestMessages, useShownLocale } from "@/lib/i18n";
import type { Messages } from "@/lib/messages";
import type { ModuleId } from "@/modules/registry";
import type {
  AssistantHintView,
  CommandAction,
  DetailTab,
  HomeCard,
  InboxItemAction,
  InboxItemView,
  ModuleEntry,
  NavEntry,
  ResourceCommand,
  SettingsPageId,
  SettingsSection,
  ShellModule,
} from "@/modules/types";
import { createModuleRests, type ModuleRests, shellModule, whenIdle } from "./module-rests";

export type { ModuleState };

/** What screens wait for before they show. */
export interface ModuleLoading {
  /**
   * Resolves once the rests of the modules that are on, and of the one
   * given, have loaded, with that one as the shell then has it.
   */
  ready(module?: string): Promise<ShellModule | undefined>;
}

interface ModulesValue {
  modules: readonly ShellModule[];
  /** Module states, or null while the panel doesn't report them. */
  states: Partial<Record<ModuleId, ModuleState>> | null;
  can: (permission: string) => boolean;
  rests: ModuleRests;
  loading: ModuleLoading;
}

const allowAll = () => true;

const noRests = createModuleRests([], async () => ({}));

const ModulesContext = createContext<ModulesValue>({
  modules: [],
  states: null,
  can: allowAll,
  rests: noRests,
  loading: { ready: async () => undefined },
});

export interface ModulesProviderProps {
  /** The modules' entries, as the registry loads them. */
  modules: readonly ModuleEntry[];
  /** Loads the rests of the entries that have one; made for the language shown when left out. */
  rests?: ModuleRests;
  /**
   * Which modules are on. Without it every module counts as on, as in
   * development before the panel reports states.
   */
  states?: Partial<Record<ModuleId, ModuleState>> | null;
  /** Whether the signed-in person has a permission; everything is allowed without it. */
  can?: (permission: string) => boolean;
  children: ReactNode;
}

/**
 * Makes the loaded modules, their states and the person's permissions
 * available to the shell. A module whose entry has a rest has only its
 * start until the rest loads: in the background once the first screen has
 * shown, or as soon as something needs it. Each rest's words join the
 * shell's when it does.
 */
export function ModulesProvider({
  modules: entries,
  rests: given,
  states = null,
  can = allowAll,
  children,
}: ModulesProviderProps) {
  const locale = useShownLocale();
  const rests = useMemo(
    () => given ?? createModuleRests(entries, (ids) => loadRestMessages(locale, ids)),
    [given, entries, locale],
  );
  const loaded = useSyncExternalStore(rests.subscribe, rests.current);
  const modules = useMemo(
    () => entries.map((entry) => shellModule(entry, loaded.rests.get(entry.id))),
    [entries, loaded.rests],
  );
  const on = entries
    .filter((entry) => isOn(states, entry.id))
    .map((entry) => entry.id)
    .join(" ");
  const loading = useMemo<ModuleLoading>(() => {
    const ids = on === "" ? [] : on.split(" ");
    return {
      ready: async (module) => {
        await rests.load(module ? [...ids, module] : ids);
        const entry = entries.find((e) => e.id === module);
        return entry && shellModule(entry, rests.current().rests.get(entry.id));
      },
    };
  }, [rests, on, entries]);
  // The first screen shows without the rests; then those of the modules
  // that are on load while the browser has nothing else to do.
  useEffect(() => whenIdle(() => void loading.ready().catch(() => {})), [loading]);
  const value = useMemo(
    () => ({ modules, states, can, rests, loading }),
    [modules, states, can, rests, loading],
  );
  return (
    <ModulesContext value={value}>
      <RestWords words={loaded.words}>{children}</RestWords>
    </ModulesContext>
  );
}

/** Puts the words of the rests that have loaded, or of others given, beside the shell's. */
export function RestWords({ words, children }: { words: Messages; children: ReactNode }) {
  const intl = useIntl();
  const messages = useMemo(
    () => ({ ...(intl.messages as Record<string, string>), ...words }),
    [intl.messages, words],
  );
  return (
    <IntlProvider
      locale={intl.locale}
      defaultLocale={intl.defaultLocale}
      messages={messages}
      onError={intl.onError}
      {...(intl.timeZone ? { timeZone: intl.timeZone } : {})}
      formats={intl.formats}
      defaultFormats={intl.defaultFormats}
      textComponent={intl.textComponent}
    >
      {children}
    </IntlProvider>
  );
}

/** What screens wait for before they show: the rests of the modules that are on. */
export function useModuleLoading(): ModuleLoading {
  return useContext(ModulesContext).loading;
}

/**
 * Whether everything these modules add has loaded, asking for their rests
 * when it hasn't: for parts that show what every module adds, such as the
 * inbox's actions, which wait until they can show all of it. A load that
 * fails is thrown to the screen's error boundary, whose retry asks again.
 */
export function useRestsReady(modules: readonly ShellModule[]): boolean {
  const { rests } = useContext(ModulesContext);
  const [failed, setFailed] = useState<{ error: unknown } | null>(null);
  const waiting = modules
    .filter((module) => module.ready === false)
    .map((module) => module.id)
    .join(" ");
  useEffect(() => {
    if (waiting === "") {
      return;
    }
    let current = true;
    rests.load(waiting.split(" ")).catch((error: unknown) => {
      if (current) {
        setFailed({ error });
      }
    });
    return () => {
      current = false;
    };
  }, [rests, waiting]);
  if (failed) {
    throw failed.error;
  }
  return waiting === "";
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

/** The modules as the shell has them. */
export type ShellModules = readonly ShellModule[];

/** The modules whose entries the shell loaded, whatever their state. */
export function useModules(): readonly ShellModule[] {
  return useContext(ModulesContext).modules;
}

/** The modules that are on, which are the ones the shell shows. */
export function useActiveModules(): readonly ShellModule[] {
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
export function modulePath(module: Pick<ShellModule, "id">, to: string): string {
  const rest = to.replace(/^\/+/, "");
  return rest === "" ? `/${module.id}` : `/${module.id}/${rest}`;
}

export interface ResolvedNavEntry extends NavEntry {
  readonly module: ShellModule;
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

export interface NavGroup {
  readonly module: ShellModule;
  /** At least one. */
  readonly entries: readonly ResolvedNavEntry[];
}

/**
 * The navigation entries of all modules, by module: each module's together,
 * sorted by order, then label, and the modules in the order they come,
 * which is the panel's. Orders only compare within a module, so one
 * module's numbering never scatters another's entries. The sidebar lists
 * them under headings of its own (nav.ts).
 */
export function navGroups(
  modules: readonly ShellModule[],
  intl: IntlShape,
  allowed: Allowed = () => true,
): NavGroup[] {
  return modules.flatMap((module) => {
    const entries = (module.nav ?? [])
      .filter((entry) => allowed(entry.permission))
      .map((entry) => ({ ...entry, module, href: modulePath(module, entry.to) }))
      .sort(byOrderThenLabel<ResolvedNavEntry>(intl, (e) => e.label));
    return entries.length > 0 ? [{ module, entries }] : [];
  });
}

/** The navigation entries of all modules, in the panel's order. */
export function navEntries(
  modules: readonly ShellModule[],
  intl: IntlShape,
  allowed: Allowed = () => true,
): ResolvedNavEntry[] {
  return navGroups(modules, intl, allowed).flatMap((group) => group.entries);
}

export interface ResolvedHomeCard extends HomeCard {
  readonly module: ShellModule;
  /** Unique across modules. */
  readonly key: string;
}

/** The home cards of all modules, sorted by order, then title. */
export function homeCards(
  modules: readonly ShellModule[],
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
  readonly module: ShellModule;
  readonly key: string;
}

/** The command-bar actions of all modules the person may run. */
export function moduleCommands(
  modules: readonly ShellModule[],
  allowed: Allowed = () => true,
): ResolvedCommand[] {
  return modules.flatMap((module) =>
    (module.commands ?? [])
      .filter((c) => allowed(c.permission))
      .map((c) => ({ ...c, module, key: `${module.id}.${c.id}` })),
  );
}

/**
 * Up to count of the commands that start something new, for the home
 * screen: each module's first, in the modules' order, then each one's
 * second, and so on, so that no one module fills the card.
 */
export function startCommands(
  modules: readonly ShellModule[],
  allowed: Allowed,
  count: number,
): ResolvedCommand[] {
  const starts = modules.map((module) => moduleCommands([module], allowed).filter((c) => c.start));
  const picked: ResolvedCommand[] = [];
  for (let round = 0; picked.length < count; round++) {
    const next = starts.flatMap((commands) => commands.slice(round, round + 1));
    if (next.length === 0) {
      break;
    }
    picked.push(...next.slice(0, count - picked.length));
  }
  return picked;
}

/** Whether what is added to some kinds' resources, or "*" for every kind's, is added to a kind's. */
function forKind(kinds: readonly string[], kind: string): boolean {
  return kinds.includes("*") || kinds.includes(kind);
}

export interface ResolvedDetailTab extends DetailTab {
  readonly module: ShellModule;
  /** Unique across modules. */
  readonly key: string;
}

/** The tabs modules add to a kind's detail screens, sorted by order, then title. */
export function detailTabs(
  modules: readonly ShellModule[],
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
  readonly module: ShellModule;
  /** Unique among an item's actions. */
  readonly key: string;
}

/** The actions modules add to an inbox item, after the panel's own, in the order of the modules. */
export function inboxActions(
  modules: readonly ShellModule[],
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
  readonly module: ShellModule;
  /** Unique across modules. */
  readonly key: string;
}

/** The sections modules add to a settings page, sorted by order, then title. */
export function settingsSections(
  modules: readonly ShellModule[],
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
  readonly module: ShellModule;
  /** Unique across modules. */
  readonly key: string;
}

/** The command-bar actions modules add for a kind's resources. */
export function resourceCommands(
  modules: readonly ShellModule[],
  kind: string,
  allowed: Allowed = () => true,
): ResolvedResourceCommand[] {
  return modules.flatMap((module) =>
    (module.resourceCommands ?? [])
      .filter((c) => forKind(c.kinds, kind) && allowed(c.permission))
      .map((c) => ({ ...c, module, key: `${module.id}.${c.id}` })),
  );
}

/**
 * Runs a command or an action a module adds, saying in a toast why it
 * failed, as opening a database in Adminer that isn't ready does: what it
 * does comes after the click, where its error would reach only the console.
 */
export function runContributed(intl: IntlShape, run: () => void | Promise<void>): void {
  Promise.resolve()
    .then(run)
    .catch((error: unknown) => toast.error(errorMessage(intl, error)));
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
  modules: readonly ShellModule[],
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
