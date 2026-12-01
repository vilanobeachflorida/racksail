import {
  type ComponentType,
  cloneElement,
  createContext,
  isValidElement,
  type FocusEvent as ReactFocusEvent,
  type ReactNode,
  type PointerEvent as ReactPointerEvent,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";
import { whenIdle } from "@/lib/idle";

export type TooltipSide = "top" | "right" | "bottom" | "left";

/** Whether a tooltip closed a moment ago, so that the next one shows at once. */
export interface TooltipSkip {
  subscribe: (listener: () => void) => () => void;
  skipping: () => boolean;
  /** Says a tooltip opened or closed; skipDelay is how long closing one skips the next's wait. */
  report: (open: boolean, skipDelay: number) => void;
}

function createSkip(): TooltipSkip {
  let skipping = false;
  let timer: number | undefined;
  const listeners = new Set<() => void>();
  const set = (next: boolean) => {
    if (next !== skipping) {
      skipping = next;
      for (const listener of listeners) {
        listener();
      }
    }
  };
  return {
    subscribe: (listener) => {
      listeners.add(listener);
      return () => listeners.delete(listener);
    },
    skipping: () => skipping,
    report: (open, skipDelay) => {
      window.clearTimeout(timer);
      if (open) {
        set(true);
      } else {
        timer = window.setTimeout(() => set(false), skipDelay);
      }
    },
  };
}

/** How long tooltips wait before they show, as a TooltipProvider sets it. */
export interface TooltipTiming {
  delayDuration: number;
  skipDelayDuration: number;
  skip: TooltipSkip;
}

const Timing = createContext<TooltipTiming>({
  delayDuration: 700,
  skipDelayDuration: 300,
  skip: createSkip(),
});

/**
 * How long the tooltips inside wait before they show, and how soon after
 * one closes the next shows without waiting, as when the pointer moves
 * along a row of buttons.
 */
export function TooltipProvider({
  delayDuration = 700,
  skipDelayDuration = 300,
  children,
}: {
  delayDuration?: number;
  skipDelayDuration?: number;
  children: ReactNode;
}) {
  const [skip] = useState(createSkip);
  const timing = useMemo(
    () => ({ delayDuration, skipDelayDuration, skip }),
    [delayDuration, skipDelayDuration, skip],
  );
  return <Timing.Provider value={timing}>{children}</Timing.Provider>;
}

/** What the tooltips' own module renders one with. */
export interface LoadedTooltipProps {
  content: ReactNode;
  children: ReactNode;
  side: TooltipSide;
  delayDuration: number;
  timing: TooltipTiming;
  /**
   * What the plain button it replaces had when the tooltips' code arrived:
   * focus, which it keeps, or the pointer, either of which shows it.
   */
  had: "focus" | "pointer" | null;
}

type Loaded = ComponentType<LoadedTooltipProps>;

// Every tooltip shares one load of the tooltips' code, which tries again
// the next time one asks if it failed. Once it's loaded, each tooltip
// replaces its button with the same button inside the tooltip, which
// mounts it anew, so a press under way finishes first: the new button
// would never see the press end.
let loaded: Loaded | undefined;
let shown: Loaded | undefined;
let loading: Promise<void> | undefined;
const listeners = new Set<() => void>();
const held = new Set<string>();

function show() {
  if (!loaded || shown || held.size > 0) {
    return;
  }
  shown = loaded;
  untrack();
  for (const listener of listeners) {
    listener();
  }
}

const pressed = (event: Event) =>
  event instanceof KeyboardEvent ? event.key : `pointer ${(event as PointerEvent).pointerId}`;
const press = (event: Event) => {
  held.add(pressed(event));
};
const release = (event: Event) => {
  held.delete(pressed(event));
  // The click a press ends in comes after it's released.
  window.setTimeout(show);
};
const forget = () => {
  held.clear();
  show();
};
const tracked: [EventTarget, string, (event: Event) => void][] = [];

function track() {
  if (tracked.length > 0 || shown) {
    return;
  }
  tracked.push(
    [document, "pointerdown", press],
    [document, "keydown", press],
    [document, "pointerup", release],
    [document, "pointercancel", release],
    [document, "keyup", release],
    [window, "blur", forget],
  );
  for (const [target, type, handler] of tracked) {
    target.addEventListener(type, handler, true);
  }
}

function untrack() {
  for (const [target, type, handler] of tracked.splice(0)) {
    target.removeEventListener(type, handler, true);
  }
}

/** Loads the tooltips' code; tooltips show once it has. */
export function loadTooltips(): Promise<void> {
  loading ??= import("./tooltip-root").then(
    (module) => {
      loaded = module.default;
      show();
    },
    (error: unknown) => {
      loading = undefined;
      throw error;
    },
  );
  return loading;
}

function preload() {
  loadTooltips().catch(() => {});
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  track();
  return () => {
    listeners.delete(listener);
    if (listeners.size === 0) {
      untrack();
    }
  };
}

const current = () => shown;

type TriggerProps = {
  onPointerEnter?: (event: ReactPointerEvent<HTMLElement>) => void;
  onPointerLeave?: (event: ReactPointerEvent<HTMLElement>) => void;
  onFocus?: (event: ReactFocusEvent<HTMLElement>) => void;
  onBlur?: (event: ReactFocusEvent<HTMLElement>) => void;
};

/**
 * A short label shown on hover and focus. It names icon-only controls for
 * people who see them; the control still needs its own aria-label. The
 * tooltips' code loads after the screen shows, when the browser is first
 * idle or once a control with a tooltip is pointed at or focused, so the
 * first screen doesn't wait for it; until then the control is shown as it
 * is.
 */
export function Tooltip({
  content,
  children,
  side = "top",
  delayDuration,
}: {
  content: ReactNode;
  children: ReactNode;
  side?: TooltipSide;
  delayDuration?: number;
}) {
  const timing = useContext(Timing);
  const Shown = useSyncExternalStore(subscribe, current, current);
  const had = useRef<LoadedTooltipProps["had"]>(null);
  useEffect(() => (Shown || loading ? undefined : whenIdle(preload)), [Shown]);
  if (Shown) {
    return (
      <Shown
        content={content}
        side={side}
        delayDuration={delayDuration ?? timing.delayDuration}
        timing={timing}
        had={had.current}
      >
        {children}
      </Shown>
    );
  }
  if (!isValidElement<TriggerProps>(children)) {
    return children;
  }
  const own = children.props;
  return cloneElement(children, {
    onPointerEnter: (event) => {
      own.onPointerEnter?.(event);
      had.current = "pointer";
      preload();
    },
    onPointerLeave: (event) => {
      own.onPointerLeave?.(event);
      if (had.current === "pointer") {
        had.current = null;
      }
    },
    onFocus: (event) => {
      own.onFocus?.(event);
      had.current = "focus";
      preload();
    },
    onBlur: (event) => {
      own.onBlur?.(event);
      if (had.current === "focus") {
        had.current = null;
      }
    },
  });
}
