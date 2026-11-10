import { createContext, type ReactNode, useContext, useEffect, useState } from "react";
import type { ResourceView } from "@/modules/types";

/** What a screen shows: a kind's resources, or one of them. */
export interface OnScreen {
  /** The kind, such as "web.site". */
  readonly kind: string;
  /** The resource, on a screen of one. */
  readonly resource?: ResourceView;
}

const OnScreenContext = createContext<OnScreen | null>(null);
const SetOnScreenContext = createContext<(what: OnScreen | null) => void>(() => {});

/** Keeps what the screen shows, for the command bar and the assistant. */
export function OnScreenProvider({ children }: { children: ReactNode }) {
  const [shown, setShown] = useState<OnScreen | null>(null);
  return (
    <SetOnScreenContext value={setShown}>
      <OnScreenContext value={shown}>{children}</OnScreenContext>
    </SetOnScreenContext>
  );
}

/**
 * Says what a screen shows, while it shows it, so the command bar offers
 * what modules add for the resource and the assistant its hints. The
 * generic screens say it themselves; a module's own screens call it.
 */
export function useShowOnScreen(what: OnScreen | null) {
  const set = useContext(SetOnScreenContext);
  const kind = what?.kind;
  const resource = what?.resource;
  useEffect(() => {
    if (!kind) {
      return;
    }
    const shown = resource ? { kind, resource } : { kind };
    set(shown);
    return () => set(null);
  }, [set, kind, resource]);
}

/** What the screen shows, as it said with useShowOnScreen. */
export function useOnScreen(): OnScreen | null {
  return useContext(OnScreenContext);
}
