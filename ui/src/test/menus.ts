import { act } from "@testing-library/react";
import { vi } from "vitest";

/**
 * Keeps menus on screen as they close until the returned function ends
 * their exit animation, as a browser plays it: a menu gives focus back to
 * its button only once it has gone, which can be after what one of its
 * items opened has taken focus. jsdom plays no animations, so menus go at
 * once without it. vi.restoreAllMocks ends the hold.
 */
export function holdMenuExits(): () => void {
  const computed = window.getComputedStyle.bind(window);
  vi.spyOn(window, "getComputedStyle").mockImplementation((element, pseudo) => {
    const style = computed(element, pseudo);
    if (!(element instanceof HTMLElement) || element.dataset.slot !== "dropdown-menu-content") {
      return style;
    }
    return new Proxy(style, {
      get: (target, key) => {
        if (key === "animationName") {
          return element.dataset.state === "closed" ? "exit" : "enter";
        }
        const value: unknown = Reflect.get(target, key, target);
        return typeof value === "function" ? value.bind(target) : value;
      },
    });
  });
  return () => {
    for (const menu of document.querySelectorAll('[data-slot="dropdown-menu-content"]')) {
      const end = new Event("animationend");
      Object.defineProperty(end, "animationName", { value: "exit" });
      act(() => {
        menu.dispatchEvent(end);
      });
    }
  };
}

/** Whether a menu is still on screen, closing or not. */
export function menuShown(): boolean {
  return document.querySelector('[data-slot="dropdown-menu-content"]') !== null;
}
