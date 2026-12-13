import { useRouter, useRouterState } from "@tanstack/react-router";
import { type RefObject, useEffect, useRef, useState } from "react";
import { typing } from "./shortcuts";

// What the Tab key can reach.
const tabbable =
  "a[href], button:not([disabled]), input:not([disabled]):not([type=hidden]), select:not([disabled]), textarea:not([disabled]), summary, [contenteditable=true], [tabindex]:not([tabindex='-1'])";

/**
 * Whether the element scrolls with nothing in it the Tab key reaches, as a
 * long page that only shows things does. The keyboard scrolls what has
 * focus, so such an element has to take focus itself.
 */
export function useNeedsFocusToScroll(ref: RefObject<HTMLElement | null>): boolean {
  const [needs, setNeeds] = useState(false);
  useEffect(() => {
    const el = ref.current;
    if (!el) {
      return;
    }
    let frame = 0;
    const check = () => {
      cancelAnimationFrame(frame);
      frame = requestAnimationFrame(() =>
        setNeeds(el.scrollHeight > el.clientHeight && el.querySelector(tabbable) === null),
      );
    };
    check();
    // Screens render and load into the element, and the window resizes it.
    const changes = new MutationObserver(check);
    changes.observe(el, {
      childList: true,
      subtree: true,
      attributes: true,
      attributeFilter: ["disabled", "href", "tabindex"],
    });
    const resizes = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(check);
    resizes?.observe(el);
    return () => {
      cancelAnimationFrame(frame);
      changes.disconnect();
      resizes?.disconnect();
    };
  }, [ref]);
  return needs;
}

/**
 * Whether focus is already in the new page where the person or the page
 * put it: on something that got focus after the navigation began, such as
 * a field the page focuses or one clicked before the page settled, or in a
 * field, where moving it would lose what they type. An open dialog keeps
 * it too, such as the form a link opens with ?new=1, which sits outside
 * the content: the page behind a dialog never takes focus from it. One on
 * its way out, as the command bar is while it fades once it has gone
 * somewhere, gives it up, or focus would go nowhere once it's gone.
 */
function placed(main: HTMLElement, active: Element | null, before: Element | null): boolean {
  if (!(active instanceof HTMLElement) || active === main) {
    return false;
  }
  const dialog = active.closest("[role=dialog],[role=alertdialog]");
  if (dialog) {
    return dialog.getAttribute("data-state") !== "closed";
  }
  return main.contains(active) && (active !== before || typing(active));
}

/**
 * Moves focus to the new page after navigating, as a full page load would,
 * and announces its title: to the page's main heading when it has one, to
 * the content area otherwise. The first page keeps the browser's own focus,
 * and so does a new page that already has focus where someone put it.
 */
export function useRouteFocus(): string {
  const router = useRouter();
  const pathname = useRouterState({ select: (s) => s.location.pathname });
  const status = useRouterState({ select: (s) => s.status });
  const shown = useRef<string | null>(null);
  // What had focus when the latest navigation began.
  const before = useRef<Element | null>(null);
  const [announcement, setAnnouncement] = useState("");
  useEffect(
    () =>
      router.subscribe("onBeforeNavigate", () => {
        before.current = document.activeElement;
      }),
    [router],
  );
  useEffect(() => {
    if (status !== "idle" || shown.current === pathname) {
      return;
    }
    const first = shown.current === null;
    shown.current = pathname;
    if (first) {
      return;
    }
    // Give the screen a moment to render its heading.
    const timer = window.setTimeout(() => {
      const main = document.getElementById("content");
      if (main && !placed(main, document.activeElement, before.current)) {
        const heading = main.querySelector<HTMLElement>("h1");
        if (heading && !heading.hasAttribute("tabindex")) {
          heading.setAttribute("tabindex", "-1");
        }
        (heading ?? main).focus({ preventScroll: false });
      }
      before.current = null;
      setAnnouncement(document.title);
    }, 50);
    return () => window.clearTimeout(timer);
  }, [pathname, status]);
  return announcement;
}

/** A polite live region that reads out page changes to screen readers. */
export function RouteAnnouncer({ text }: { text: string }) {
  return (
    <p aria-live="polite" aria-atomic="true" className="sr-only">
      {text}
    </p>
  );
}
