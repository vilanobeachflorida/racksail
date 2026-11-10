import { type ComponentType, type LazyExoticComponent, lazy } from "react";
import type { LazyComponent } from "@/modules/types";

// One lazy component per loader, so re-rendering never loads or remounts
// what a module adds.
const lazies = new WeakMap<object, unknown>();

/** The component a module's lazily loaded part is, loaded the first time it renders. */
export function lazyContribution<P extends object>(load: LazyComponent<P>): ComponentType<P> {
  let found = lazies.get(load) as LazyExoticComponent<ComponentType<P>> | undefined;
  if (!found) {
    found = lazy(load);
    lazies.set(load, found);
  }
  return found;
}

/**
 * Forgets the component of a loader, so the next render loads it again: a
 * lazy component keeps the failure of a load that failed, such as a chunk
 * a network blip or a new release took away.
 */
export function forgetContribution(load: object) {
  lazies.delete(load);
}
