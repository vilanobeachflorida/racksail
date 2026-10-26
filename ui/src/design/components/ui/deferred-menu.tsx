import {
  type ComponentProps,
  type ComponentType,
  cloneElement,
  type KeyboardEvent,
  type ReactElement,
  type ReactNode,
  useEffect,
  useState,
} from "react";
import { Tooltip } from "./tooltip";

/** One entry of a deferred menu. */
export type MenuEntry =
  | { kind: "label"; key: string; content: ReactNode; className?: string }
  | { kind: "separator"; key: string }
  | {
      kind: "item";
      key: string;
      content: ReactNode;
      onSelect?: () => void;
      /** Whether content is a link the item becomes, such as a router Link. */
      link?: boolean;
      destructive?: boolean;
    }
  | {
      kind: "radio";
      key: string;
      value: string;
      onValueChange: (value: string) => void;
      options: { value: string; content: ReactNode }[];
    };

/** What a deferred menu shows, and how its content sits against its button. */
export interface DeferredMenuSpec {
  /** The button that opens the menu. */
  trigger: ReactElement<ComponentProps<"button">>;
  /** What the button's tooltip says, if it has one. */
  tooltip?: ReactNode;
  entries: MenuEntry[];
  align?: "start" | "center" | "end";
  contentClassName?: string;
}

/** What the menu's own module renders it with: open, since its button was pressed. */
export type LoadedMenuProps = DeferredMenuSpec;

type Loaded = ComponentType<LoadedMenuProps>;

// Every deferred menu shares one load of the menus' code. A load that
// failed, such as when the panel was updated since the page loaded, is
// tried again the next time a menu asks.
let loaded: Loaded | undefined;
let loading: Promise<Loaded> | undefined;

function loadMenu(): Promise<Loaded> {
  loading ??= import("./menu-entries").then(
    (module) => {
      loaded = module.default;
      return module.default;
    },
    (error: unknown) => {
      loading = undefined;
      throw error;
    },
  );
  return loading;
}

/** Loads the menus' code ahead of a press, which tries again if this fails. */
function preload() {
  loadMenu().catch(() => {});
}

/** Runs fn once the browser has nothing else to do, and returns what cancels it. */
function whenIdle(fn: () => void): () => void {
  if (typeof window.requestIdleCallback === "function") {
    const id = window.requestIdleCallback(fn, { timeout: 2000 });
    return () => window.cancelIdleCallback(id);
  }
  const id = window.setTimeout(fn, 200);
  return () => window.clearTimeout(id);
}

/**
 * A dropdown menu whose code loads after the screen shows, so the menus
 * the first screen has stay out of what it loads before it renders. The
 * code loads when the browser is first idle, or when the menu's button is
 * pointed at or focused; until the button is pressed it is a plain button
 * that looks the same, and pressing it opens the menu, which from then on
 * is the menu itself.
 */
export function DeferredMenu(spec: DeferredMenuSpec) {
  const [Menu, setMenu] = useState<Loaded | undefined>(undefined);
  const [pressed, setPressed] = useState(false);
  useEffect(() => {
    if (loaded) {
      return;
    }
    return whenIdle(preload);
  }, []);
  if (Menu) {
    return <Menu {...spec} />;
  }
  const open = () => {
    if (pressed) {
      return;
    }
    setPressed(true);
    loadMenu().then(
      (menu) => setMenu(() => menu),
      // The button stays a button that can be pressed again.
      () => setPressed(false),
    );
  };
  const button = cloneElement(spec.trigger, {
    "aria-haspopup": "menu",
    "aria-expanded": false,
    onPointerDown: open,
    onClick: open,
    onKeyDown: (event: KeyboardEvent<HTMLButtonElement>) => {
      if (event.key === "ArrowDown" || event.key === "Enter" || event.key === " ") {
        event.preventDefault();
        open();
      }
    },
    onPointerEnter: preload,
    onFocus: preload,
  });
  return spec.tooltip ? <Tooltip content={spec.tooltip}>{button}</Tooltip> : button;
}
