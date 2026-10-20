import {
  Component,
  type ComponentType,
  type LazyExoticComponent,
  lazy,
  type ReactNode,
  Suspense,
} from "react";
import type { LazyComponent } from "@/modules/types";
import { useActiveModules, usePermission } from "./modules";

// One lazy component per loader, so re-rendering never loads or remounts
// an overlay.
const loaded = new WeakMap<LazyComponent, LazyExoticComponent<ComponentType>>();

function overlayOf(load: LazyComponent): ComponentType {
  let found = loaded.get(load);
  if (!found) {
    found = lazy(load);
    loaded.set(load, found);
  }
  return found;
}

/** Keeps an overlay that fails from showing anything, on every screen. */
class Quiet extends Component<{ children: ReactNode }, { failed: boolean }> {
  override state = { failed: false };

  static getDerivedStateFromError() {
    return { failed: true };
  }

  override render() {
    return this.state.failed ? null : this.props.children;
  }
}

/**
 * What the modules that are on show in front of every screen, for those who
 * may see it. One that fails to load or to render shows nothing, rather than
 * an error on every screen; it is kept small and loads after the first
 * screen, so it costs the first load nothing.
 */
export function ModuleOverlays() {
  const modules = useActiveModules();
  const allowed = usePermission();
  return modules.flatMap((module) =>
    (module.overlays ?? [])
      .filter((o) => allowed(o.permission))
      .map((o) => {
        const Overlay = overlayOf(o.overlay);
        return (
          <Quiet key={`${module.id}:${o.id}`}>
            <Suspense fallback={null}>
              <Overlay />
            </Suspense>
          </Quiet>
        );
      }),
  );
}
