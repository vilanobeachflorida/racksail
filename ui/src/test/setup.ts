import "@testing-library/jest-dom/vitest";
import { cleanup, configure } from "@testing-library/react";
import { toast } from "sonner";
import { afterEach } from "vitest";
import { failOnConsole } from "./console";

// Before the cleanup below, so it hears what unmounting says too, as hooks
// after a test run in the reverse order of these.
failOnConsole();

// What a test finds or waits for may take a few seconds to show on a busy
// machine, as everything a test waits on does within testTimeout.
configure({ asyncUtilTimeout: 5_000 });

// jsdom leaves out browser features the UI uses. These stand-ins do
// nothing, or as little as the components need, so tests can render them.
// Tests of Node scripts have no window.
if (typeof window !== "undefined") {
  // jsdom has no layout, so it can't scroll; the router restores the scroll
  // position on every navigation.
  window.scrollTo = () => {};
  Element.prototype.scrollIntoView = () => {};

  // No media query matches, as on a narrow light-mode screen without
  // preferences; tests that need one replace this.
  window.matchMedia = (query: string) =>
    ({
      matches: false,
      media: query,
      onchange: null,
      addEventListener: () => {},
      removeEventListener: () => {},
      addListener: () => {},
      removeListener: () => {},
      dispatchEvent: () => false,
    }) as MediaQueryList;

  window.ResizeObserver ??= class {
    observe() {}
    unobserve() {}
    disconnect() {}
  };

  // Radix reads pointer capture on its controls.
  Element.prototype.hasPointerCapture ??= () => false;
  Element.prototype.setPointerCapture ??= () => {};
  Element.prototype.releasePointerCapture ??= () => {};

  // Charts draw on a canvas; a context that accepts every call lets them
  // render without one.
  const context = new Proxy(
    {},
    {
      get: (_target, key) => {
        if (key === "measureText") {
          return () => ({ width: 10 });
        }
        if (key === "canvas") {
          return document.createElement("canvas");
        }
        return () => {};
      },
      set: () => true,
    },
  );
  HTMLCanvasElement.prototype.getContext = (() =>
    context) as unknown as typeof HTMLCanvasElement.prototype.getContext;
  // uPlot builds its lines as Path2D objects.
  globalThis.Path2D ??= class {
    addPath() {}
    closePath() {}
    moveTo() {}
    lineTo() {}
    bezierCurveTo() {}
    quadraticCurveTo() {}
    arc() {}
    arcTo() {}
    ellipse() {}
    rect() {}
    roundRect() {}
  } as unknown as typeof Path2D;

  // Virtualized tables measure their scrolling area, with or without its
  // borders, and their rows; give them the size of a laptop screen's table
  // and of comfortable rows, so the rows in view render as they would in a
  // browser.
  for (const [prop, table, row] of [
    ["offsetHeight", 640, 44],
    ["offsetWidth", 1024, 1024],
    ["clientHeight", 640, 44],
    ["clientWidth", 1024, 1024],
  ] as const) {
    const original = Object.getOwnPropertyDescriptor(HTMLElement.prototype, prop);
    Object.defineProperty(HTMLElement.prototype, prop, {
      configurable: true,
      get(this: HTMLElement) {
        switch (this.getAttribute("role")) {
          case "table":
            return table;
          case "row":
            return row;
          default:
            return original?.get?.call(this) ?? 0;
        }
      },
    });
  }

  // The code editor measures text through ranges.
  Range.prototype.getClientRects ??= () => [] as unknown as DOMRectList;
  Range.prototype.getBoundingClientRect ??= () => new DOMRect();

  window.URL.createObjectURL ??= () => "blob:test";
  window.URL.revokeObjectURL ??= () => {};

  // jsdom doesn't know the search element, which browsers have had since
  // 2023, and React warns of a tag the browser doesn't know.
  const createElement = Document.prototype.createElement;
  Document.prototype.createElement = function (
    this: Document,
    ...args: Parameters<Document["createElement"]>
  ) {
    const element = createElement.apply(this, args);
    if (element.localName === "search") {
      Object.defineProperty(element, Symbol.toStringTag, { value: "HTMLElement" });
    }
    return element;
  } as Document["createElement"];
}

afterEach(() => {
  cleanup();
  // Sonner keeps its toasts in the module and shows a new toaster those
  // still up, so a toast showing as a test ends came back in the next test
  // that renders the shell, its timers started over, and they could run out
  // once the test file's window was gone. With no toaster left on the page,
  // dismissing them only forgets them.
  toast.dismiss();
  if (typeof window !== "undefined") {
    window.localStorage.clear();
    for (const attr of [
      "lang",
      "dir",
      "data-theme",
      "data-contrast",
      "data-density",
      "data-text-size",
      "data-motion",
    ]) {
      document.documentElement.removeAttribute(attr);
    }
  }
});
