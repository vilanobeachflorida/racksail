import { type DropdownMenu as MenuPrimitive, Slot, Tooltip as TooltipPrimitive } from "radix-ui";
import {
  type ComponentProps,
  createContext,
  type KeyboardEvent,
  type PointerEvent,
  type ReactNode,
  type Ref,
  type RefObject,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { cn } from "@/lib/utils";
import { floatingClasses } from "./floating";

export const TooltipProvider = TooltipPrimitive.Provider;

/**
 * A short label shown on hover and focus. It names icon-only controls for
 * people who see them; the control still needs its own aria-label.
 */
export function Tooltip({
  content,
  children,
  side = "top",
  delayDuration,
}: {
  content: ReactNode;
  children: ReactNode;
  side?: ComponentProps<typeof TooltipPrimitive.Content>["side"];
  delayDuration?: number;
}) {
  return (
    <TooltipPrimitive.Root {...(delayDuration === undefined ? {} : { delayDuration })}>
      <TooltipPrimitive.Trigger asChild>{children}</TooltipPrimitive.Trigger>
      <TooltipPrimitive.Portal>
        <TooltipPrimitive.Content
          data-slot="tooltip-content"
          side={side}
          sideOffset={6}
          className={cn(
            floatingClasses,
            "max-w-64 border-transparent bg-foreground px-2 py-1 text-background text-xs",
          )}
        >
          {content}
        </TooltipPrimitive.Content>
      </TooltipPrimitive.Portal>
    </TooltipPrimitive.Root>
  );
}

// Menus load their code the first time one is about to open, or once the
// browser is idle after the first screen has shown, whichever comes first:
// no screen needs them to appear, and they and what positions them are much
// of what the first screen would download otherwise. Until then a menu's
// trigger is the same button, which asks for the menu to open as soon as
// its code is there.

type Menus = typeof import("./menu");

let menus: Menus | null = null;
let loading: Promise<Menus> | null = null;

/** Loads the menus' code, once; a load that failed is tried again. */
export function loadMenus(): Promise<Menus> {
  loading ??= import("./menu").then(
    (loaded) => {
      menus = loaded;
      return loaded;
    },
    (error: unknown) => {
      loading = null;
      throw error;
    },
  );
  return loading;
}

/** Runs load when the browser has nothing else to do; returns what cancels it. */
function whenIdle(load: () => void): () => void {
  if (typeof window.requestIdleCallback === "function") {
    const id = window.requestIdleCallback(load, { timeout: 2000 });
    return () => window.cancelIdleCallback(id);
  }
  const id = window.setTimeout(load, 200);
  return () => window.clearTimeout(id);
}

interface MenuState {
  menus: Menus | null;
  /** Opens the menu once its code is there. */
  ask: () => void;
  /** Starts loading its code, as the pointer or focus comes to the trigger. */
  prefetch: () => void;
  /** The trigger shown until then, and whether it had the focus. */
  pending: RefObject<HTMLButtonElement | null>;
  refocus: RefObject<boolean>;
}

/** Sets both refs to the same element. */
function useRefs<T>(a: Ref<T> | undefined, b: Ref<T> | undefined): (node: T | null) => void {
  return useCallback(
    (node: T | null) => {
      for (const ref of [a, b]) {
        if (typeof ref === "function") {
          ref(node);
        } else if (ref) {
          ref.current = node;
        }
      }
    },
    [a, b],
  );
}

const MenuContext = createContext<MenuState | null>(null);

// What a menu's parts render with is what their own DropdownMenu has
// loaded, never what another menu loaded meanwhile: a trigger of the menus'
// code inside a DropdownMenu still standing in for it would find no menu.
function menusOf(state: MenuState | null): Menus | null {
  return state ? state.menus : menus;
}

function useMenus(part: string): Menus {
  const loaded = menusOf(useContext(MenuContext));
  if (!loaded) {
    throw new Error(`${part} is only shown inside an open DropdownMenu`);
  }
  return loaded;
}

export function DropdownMenu({
  open,
  defaultOpen,
  onOpenChange,
  ...props
}: ComponentProps<typeof MenuPrimitive.Root>) {
  const [loaded, setLoaded] = useState<Menus | null>(menus);
  const [asked, setAsked] = useState(false);
  const pending = useRef<HTMLButtonElement | null>(null);
  const refocus = useRef(false);
  const load = useCallback(() => {
    void loadMenus().then(
      (code) => {
        // The menu's own trigger takes the place of the one shown until
        // now, and the focus stays where it was.
        refocus.current = pending.current !== null && pending.current === document.activeElement;
        setLoaded(code);
      },
      () => {
        // The trigger stays as it is, and asks again when it is used.
      },
    );
  }, []);
  // A menu someone opens from outside loads at once; the others wait for
  // the browser to be idle.
  const now = Boolean(open || defaultOpen || asked);
  useEffect(() => {
    if (loaded) {
      return;
    }
    if (now) {
      load();
      return;
    }
    return whenIdle(load);
  }, [loaded, now, load]);
  const ask = useCallback(() => {
    if (open === undefined) {
      setAsked(true);
    } else {
      onOpenChange?.(true);
    }
    load();
  }, [open, onOpenChange, load]);
  const state = useMemo<MenuState>(
    () => ({ menus: loaded, ask, prefetch: load, pending, refocus }),
    [loaded, ask, load],
  );
  if (!loaded) {
    return <MenuContext.Provider value={state}>{props.children}</MenuContext.Provider>;
  }
  const { Root } = loaded;
  return (
    <MenuContext.Provider value={state}>
      <Root
        {...props}
        {...(open === undefined ? {} : { open })}
        {...(defaultOpen || asked ? { defaultOpen: true } : {})}
        {...(onOpenChange ? { onOpenChange } : {})}
      />
    </MenuContext.Provider>
  );
}

/** What a trigger does before its menu's code is there: ask for it to open. */
function PendingTrigger({
  state,
  asChild,
  onPointerDown,
  onPointerEnter,
  onKeyDown,
  onFocus,
  disabled,
  ref,
  ...props
}: ComponentProps<typeof MenuPrimitive.Trigger> & { state: MenuState }) {
  const Comp = asChild ? Slot.Root : "button";
  const refs = useRefs<HTMLButtonElement>(ref, state.pending);
  return (
    <Comp
      {...(asChild ? {} : { type: "button" as const })}
      aria-haspopup="menu"
      aria-expanded={false}
      data-state="closed"
      {...(disabled ? { disabled: true, "data-disabled": "" } : {})}
      {...props}
      ref={refs}
      onPointerEnter={(event: PointerEvent<HTMLButtonElement>) => {
        onPointerEnter?.(event);
        state.prefetch();
      }}
      onFocus={(event) => {
        onFocus?.(event);
        state.prefetch();
      }}
      onPointerDown={(event: PointerEvent<HTMLButtonElement>) => {
        onPointerDown?.(event);
        // As the menu's own trigger does: the main button opens it.
        if (!event.defaultPrevented && !disabled && event.button === 0 && !event.ctrlKey) {
          event.preventDefault();
          state.ask();
        }
      }}
      onKeyDown={(event: KeyboardEvent<HTMLButtonElement>) => {
        onKeyDown?.(event);
        if (
          !event.defaultPrevented &&
          !disabled &&
          ["Enter", " ", "ArrowDown"].includes(event.key)
        ) {
          event.preventDefault();
          state.ask();
        }
      }}
    />
  );
}

export function DropdownMenuTrigger({
  ref,
  ...props
}: ComponentProps<typeof MenuPrimitive.Trigger>) {
  const state = useContext(MenuContext);
  const loaded = menusOf(state);
  const refocus = state?.refocus;
  const focus = useCallback(
    (node: HTMLButtonElement | null) => {
      if (node && refocus?.current) {
        refocus.current = false;
        node.focus();
      }
    },
    [refocus],
  );
  const refs = useRefs<HTMLButtonElement>(ref, focus);
  if (!loaded) {
    if (!state) {
      throw new Error("DropdownMenuTrigger is shown inside a DropdownMenu");
    }
    return <PendingTrigger state={state} ref={ref} {...props} />;
  }
  return <loaded.Trigger {...props} ref={refs} />;
}

export function DropdownMenuContent(props: ComponentProps<typeof MenuPrimitive.Content>) {
  const loaded = menusOf(useContext(MenuContext));
  // A menu is closed until its code is there.
  if (!loaded) {
    return null;
  }
  return <loaded.Content {...props} />;
}

export function DropdownMenuGroup(props: ComponentProps<typeof MenuPrimitive.Group>) {
  const { Group } = useMenus("DropdownMenuGroup");
  return <Group {...props} />;
}

export function DropdownMenuSub(props: ComponentProps<typeof MenuPrimitive.Sub>) {
  const { Sub } = useMenus("DropdownMenuSub");
  return <Sub {...props} />;
}

export function DropdownMenuRadioGroup(props: ComponentProps<typeof MenuPrimitive.RadioGroup>) {
  const { RadioGroup } = useMenus("DropdownMenuRadioGroup");
  return <RadioGroup {...props} />;
}

export function DropdownMenuItem(
  props: ComponentProps<typeof MenuPrimitive.Item> & { destructive?: boolean },
) {
  const { Item } = useMenus("DropdownMenuItem");
  return <Item {...props} />;
}

export function DropdownMenuCheckboxItem(props: ComponentProps<typeof MenuPrimitive.CheckboxItem>) {
  const { CheckboxItem } = useMenus("DropdownMenuCheckboxItem");
  return <CheckboxItem {...props} />;
}

export function DropdownMenuRadioItem(props: ComponentProps<typeof MenuPrimitive.RadioItem>) {
  const { RadioItem } = useMenus("DropdownMenuRadioItem");
  return <RadioItem {...props} />;
}

export function DropdownMenuLabel(props: ComponentProps<typeof MenuPrimitive.Label>) {
  const { Label } = useMenus("DropdownMenuLabel");
  return <Label {...props} />;
}

export function DropdownMenuSeparator(props: ComponentProps<typeof MenuPrimitive.Separator>) {
  const { Separator } = useMenus("DropdownMenuSeparator");
  return <Separator {...props} />;
}

export function DropdownMenuShortcut({ className, ...props }: ComponentProps<"span">) {
  return (
    <span
      className={cn("ms-auto text-muted-foreground text-xs tracking-wide", className)}
      {...props}
    />
  );
}

export function DropdownMenuSubTrigger(props: ComponentProps<typeof MenuPrimitive.SubTrigger>) {
  const { SubTrigger } = useMenus("DropdownMenuSubTrigger");
  return <SubTrigger {...props} />;
}

export function DropdownMenuSubContent(props: ComponentProps<typeof MenuPrimitive.SubContent>) {
  const { SubContent } = useMenus("DropdownMenuSubContent");
  return <SubContent {...props} />;
}
