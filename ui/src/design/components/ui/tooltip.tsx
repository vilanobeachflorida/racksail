import { Slot } from "radix-ui";
import {
  createContext,
  type PointerEvent,
  type ReactNode,
  type RefObject,
  useContext,
  useEffect,
  useId,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { createPortal } from "react-dom";
import { cn } from "@/lib/utils";
import { floatingClasses } from "./floating";

// Tooltips are the panel's own rather than Radix's: the shell shows them
// from its first screen, and Radix's tooltip brings the positioning and
// dismissing code of every floating part with it, more than the rest of
// the top bar weighs. A tooltip is a line of text beside its control, so
// it needs little of that.

export type TooltipSide = "top" | "right" | "bottom" | "left";

/** How far a tooltip sits from its control, and keeps from the window's edges, in pixels. */
const gap = 6;
const margin = 8;
// Once a tooltip closes, the next one opens at once for this long, so
// pointing along a row of controls doesn't wait at each one.
const skipDelay = 300;

/** What the tooltips under one provider share: how long they wait, and which one shows. */
interface Group {
  delay: number;
  shown: { close: () => void } | null;
  warmUntil: number;
}

const GroupContext = createContext<Group | null>(null);
const ungrouped: Group = { delay: 700, shown: null, warmUntil: 0 };

/** Gives the tooltips inside it how long they wait to open, and shows one of them at a time. */
export function TooltipProvider({
  delayDuration = 700,
  children,
}: {
  delayDuration?: number;
  children: ReactNode;
}) {
  const group = useMemo<Group>(
    () => ({ delay: delayDuration, shown: null, warmUntil: 0 }),
    [delayDuration],
  );
  return <GroupContext value={group}>{children}</GroupContext>;
}

/**
 * Where a tooltip goes: on the side asked for, or the opposite one when
 * that doesn't fit and the opposite does, centred on its control and kept
 * inside the window.
 */
export function placeTooltip(
  anchor: Pick<DOMRect, "top" | "right" | "bottom" | "left" | "width" | "height">,
  size: { width: number; height: number },
  side: TooltipSide,
  view: { width: number; height: number },
): { side: TooltipSide; top: number; left: number } {
  const fits: Record<TooltipSide, boolean> = {
    top: anchor.top - gap - size.height >= margin,
    bottom: anchor.bottom + gap + size.height <= view.height - margin,
    left: anchor.left - gap - size.width >= margin,
    right: anchor.right + gap + size.width <= view.width - margin,
  };
  const opposite = { top: "bottom", bottom: "top", left: "right", right: "left" } as const;
  const placed = fits[side] || !fits[opposite[side]] ? side : opposite[side];
  const within = (start: number, length: number, room: number) =>
    Math.max(margin, Math.min(start, room - length - margin));
  if (placed === "top" || placed === "bottom") {
    return {
      side: placed,
      top: placed === "top" ? anchor.top - gap - size.height : anchor.bottom + gap,
      left: within(anchor.left + anchor.width / 2 - size.width / 2, size.width, view.width),
    };
  }
  return {
    side: placed,
    top: within(anchor.top + anchor.height / 2 - size.height / 2, size.height, view.height),
    left: placed === "left" ? anchor.left - gap - size.width : anchor.right + gap,
  };
}

type OpenState = "delayed-open" | "instant-open";

function TooltipContent({
  id,
  state,
  side,
  anchor,
  children,
}: {
  id: string;
  state: OpenState;
  side: TooltipSide;
  anchor: RefObject<HTMLElement | null>;
  children: ReactNode;
}) {
  const ref = useRef<HTMLDivElement>(null);
  const [place, setPlace] = useState<ReturnType<typeof placeTooltip> | null>(null);
  useLayoutEffect(() => {
    const measure = () => {
      const trigger = anchor.current;
      const content = ref.current;
      if (trigger && content) {
        const view = { width: window.innerWidth, height: window.innerHeight };
        setPlace(
          placeTooltip(
            trigger.getBoundingClientRect(),
            content.getBoundingClientRect(),
            side,
            view,
          ),
        );
      }
    };
    measure();
    window.addEventListener("resize", measure);
    // Text that changes while it shows, such as "Copied", changes its size.
    const resized = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(measure);
    if (ref.current) {
      resized?.observe(ref.current);
    }
    return () => {
      window.removeEventListener("resize", measure);
      resized?.disconnect();
    };
  }, [anchor, side]);
  return createPortal(
    <div
      ref={ref}
      id={id}
      role="tooltip"
      data-slot="tooltip-content"
      data-state={state}
      data-side={place?.side ?? side}
      // Hidden until it has been measured, so it never shows out of place.
      style={{
        position: "fixed",
        top: place?.top ?? 0,
        left: place?.left ?? 0,
        visibility: place ? "visible" : "hidden",
      }}
      className={cn(
        floatingClasses,
        "pointer-events-none max-w-64 border-transparent bg-foreground px-2 py-1 text-background text-xs",
      )}
    >
      {children}
    </div>,
    document.body,
  );
}

/**
 * A short label shown on hover and focus. It names icon-only controls for
 * people who see them; the control still needs its own aria-label. It
 * opens at once on focus and after its provider's delay on hover, but not
 * for touch, and closes when the control is pressed, left or blurred, on
 * Escape, and when what holds the control scrolls.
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
  const group = useContext(GroupContext) ?? ungrouped;
  const id = useId();
  const trigger = useRef<HTMLElement>(null);
  const timer = useRef(0);
  const pressing = useRef(false);
  // Whether the pointer has already opened this tooltip since it came over
  // the control: once closed, it stays closed until the pointer leaves.
  const pointed = useRef(false);
  const [state, setState] = useState<OpenState | null>(null);
  const says = content !== null && content !== undefined && content !== "";
  const shown = state !== null && says;
  // This tooltip as its group knows it, so the next one to open can close it.
  const self = useMemo(() => {
    const tooltip = {
      close: () => {
        window.clearTimeout(timer.current);
        timer.current = 0;
        if (group.shown === tooltip) {
          group.shown = null;
          group.warmUntil = Date.now() + skipDelay;
        }
        setState(null);
      },
    };
    return tooltip;
  }, [group]);
  const close = () => self.close();

  const open = (how: OpenState) => {
    window.clearTimeout(timer.current);
    timer.current = 0;
    if (!says) {
      return;
    }
    if (group.shown !== self) {
      group.shown?.close();
      group.shown = self;
    }
    setState(how);
  };

  useEffect(() => {
    if (!shown) {
      return;
    }
    const onKey = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        // The tooltip is what's on top, so Escape closes only it: the dialog
        // or menu it shows over sees the key as handled and stays open.
        event.preventDefault();
        self.close();
      }
    };
    const onScroll = (event: Event) => {
      if (
        event.target instanceof Node &&
        trigger.current &&
        event.target.contains(trigger.current)
      ) {
        self.close();
      }
    };
    // Ahead of the dialogs and menus, which listen on the document.
    window.addEventListener("keydown", onKey, { capture: true });
    window.addEventListener("scroll", onScroll, { capture: true, passive: true });
    return () => {
      window.removeEventListener("keydown", onKey, { capture: true });
      window.removeEventListener("scroll", onScroll, { capture: true });
    };
  }, [shown, self]);
  useEffect(
    () => () => {
      window.clearTimeout(timer.current);
      if (group.shown === self) {
        group.shown = null;
      }
    },
    [group, self],
  );

  const onPointerMove = (event: PointerEvent) => {
    if (event.pointerType === "touch" || pointed.current || state !== null || pressing.current) {
      return;
    }
    pointed.current = true;
    if (group.shown || Date.now() < group.warmUntil) {
      open("instant-open");
      return;
    }
    timer.current = window.setTimeout(() => open("delayed-open"), delayDuration ?? group.delay);
  };
  const onPointerDown = () => {
    // Pressing focuses the control, which shouldn't open what pressing closed.
    pressing.current = true;
    document.addEventListener(
      "pointerup",
      () => {
        pressing.current = false;
      },
      { once: true },
    );
    close();
  };
  return (
    <>
      <Slot.Root
        ref={trigger}
        aria-describedby={shown ? id : undefined}
        onPointerMove={onPointerMove}
        onPointerLeave={() => {
          pointed.current = false;
          close();
        }}
        onPointerDown={onPointerDown}
        onClick={close}
        onFocus={() => {
          if (!pressing.current) {
            open("instant-open");
          }
        }}
        onBlur={close}
      >
        {children}
      </Slot.Root>
      {shown ? (
        <TooltipContent id={id} state={state} side={side} anchor={trigger}>
          {content}
        </TooltipContent>
      ) : null}
    </>
  );
}
