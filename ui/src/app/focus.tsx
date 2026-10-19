import { useRouter, useRouterState } from "@tanstack/react-router";
import { useEffect, useRef, useState } from "react";
import { typing } from "./shortcuts";

/**
 * Whether focus is already in the new page where the person or the page
 * put it: on something that got focus after the navigation began, such as
 * a field the page focuses or one clicked before the page settled, or in a
 * field, where moving it would lose what they type.
 */
function placed(main: HTMLElement, active: Element | null, before: Element | null): boolean {
  if (!(active instanceof HTMLElement) || active === main || !main.contains(active)) {
    return false;
  }
  return active !== before || typing(active);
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
