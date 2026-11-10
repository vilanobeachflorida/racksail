import type { Messages } from "@/lib/messages";
import type { ModuleId } from "@/modules/registry";
import {
  hasRest,
  type ModuleEntry,
  type ModuleRest,
  type ModuleStart,
  type ShellModule,
} from "@/modules/types";

/** What has loaded of the modules' rests: each module's part, and their words. */
export interface LoadedRests {
  readonly rests: ReadonlyMap<ModuleId, ModuleRest>;
  readonly words: Messages;
}

/**
 * Loads the rests of the module entries that have one, with their words,
 * each once. What loads together shows together: a module's part and its
 * words arrive in the same update.
 */
export interface ModuleRests {
  /**
   * Resolves once the rests of these modules have loaded. Ids of modules
   * without a rest, or of none at all, are ready already. A load that
   * fails is tried again the next time something asks.
   */
  load(ids: readonly string[]): Promise<void>;
  /** What has loaded so far, a new object whenever more has. */
  current(): LoadedRests;
  subscribe(listener: () => void): () => void;
}

const nothing: LoadedRests = { rests: new Map(), words: {} };

/** Loads the rests of entries, with words from loadWords. */
export function createModuleRests(
  entries: readonly ModuleEntry[],
  loadWords: (ids: readonly ModuleId[]) => Promise<Messages>,
): ModuleRests {
  const starts = new Map<string, ModuleStart>();
  for (const entry of entries) {
    if (hasRest(entry)) {
      starts.set(entry.id, entry);
    }
  }
  const loading = new Map<string, Promise<void>>();
  const listeners = new Set<() => void>();
  let loaded = nothing;
  return {
    load(ids) {
      const wanted = [...new Set(ids)].filter(
        (id) => starts.has(id) && !loaded.rests.has(id as ModuleId),
      ) as ModuleId[];
      const missing = wanted.filter((id) => !loading.has(id));
      if (missing.length > 0) {
        const batch = Promise.all([
          Promise.all(missing.map((id) => starts.get(id)?.rest())),
          loadWords(missing),
        ]).then(([parts, words]) => {
          const rests = new Map(loaded.rests);
          missing.forEach((id, i) => {
            const part = parts[i]?.default;
            if (part) {
              rests.set(id, part);
            }
          });
          loaded = { rests, words: { ...loaded.words, ...words } };
          for (const id of missing) {
            loading.delete(id);
          }
          for (const listener of listeners) {
            listener();
          }
        });
        for (const id of missing) {
          loading.set(id, batch);
        }
        batch.catch(() => {
          for (const id of missing) {
            if (loading.get(id) === batch) {
              loading.delete(id);
            }
          }
        });
      }
      return Promise.all(wanted.map((id) => loading.get(id))).then(() => {});
    },
    current: () => loaded,
    subscribe(listener) {
      listeners.add(listener);
      return () => {
        listeners.delete(listener);
      };
    },
  };
}

/** A module as the shell has it, with its rest when that has loaded. */
export function shellModule(entry: ModuleEntry, rest: ModuleRest | undefined): ShellModule {
  if (!hasRest(entry)) {
    return entry;
  }
  const { rest: _load, ...start } = entry;
  return rest ? { ...start, ...rest, ready: true } : { ...start, ready: false };
}

/** Runs run once the browser has nothing else to do, and returns what cancels it. */
export function whenIdle(run: () => void): () => void {
  if (typeof window.requestIdleCallback === "function") {
    const id = window.requestIdleCallback(run, { timeout: 2000 });
    return () => window.cancelIdleCallback(id);
  }
  const id = window.setTimeout(run, 200);
  return () => window.clearTimeout(id);
}
