import { render, screen, waitFor } from "@testing-library/react";
import { type ReactNode, useRef } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { useNeedsFocusToScroll } from "./focus";

/** A box that says whether it needs focus to scroll, in data-needs. */
function Box({ children }: { children?: ReactNode }) {
  const ref = useRef<HTMLDivElement>(null);
  const needs = useNeedsFocusToScroll(ref);
  return (
    <div ref={ref} data-testid="box" data-needs={String(needs)}>
      {children}
    </div>
  );
}

/** Waits for the frame the hook checks in. */
const frame = () => new Promise((resolve) => requestAnimationFrame(resolve));

describe("whether something that scrolls needs focus to scroll", () => {
  // Nothing is laid out here, so the box says how tall it and what it
  // holds are, and holds more than it shows unless told otherwise.
  let holds = 900;
  beforeEach(() => {
    holds = 900;
    vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockImplementation(function (
      this: HTMLElement,
    ) {
      return this.dataset.testid === "box" ? holds : 0;
    });
    vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockImplementation(function (
      this: HTMLElement,
    ) {
      return this.dataset.testid === "box" ? 300 : 0;
    });
  });
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("does while it holds nothing the Tab key reaches, and stops once it does", async () => {
    const { rerender } = render(
      <Box>
        <p>Only text to read</p>
      </Box>,
    );
    const box = screen.getByTestId("box");
    await waitFor(() => expect(box).toHaveAttribute("data-needs", "true"));

    rerender(
      <Box>
        <p>Only text to read</p>
        <button type="button">Act</button>
      </Box>,
    );
    await waitFor(() => expect(box).toHaveAttribute("data-needs", "false"));

    // A button that is switched off can't take focus either.
    rerender(
      <Box>
        <p>Only text to read</p>
        <button type="button" disabled>
          Act
        </button>
      </Box>,
    );
    await waitFor(() => expect(box).toHaveAttribute("data-needs", "true"));

    rerender(
      <Box>
        <p>Only text to read</p>
        <a href="/elsewhere">Elsewhere</a>
      </Box>,
    );
    await waitFor(() => expect(box).toHaveAttribute("data-needs", "false"));
  });

  it("doesn't when what it holds fits", async () => {
    holds = 300;
    render(
      <Box>
        <p>Only text to read</p>
      </Box>,
    );
    await frame();
    await frame();
    expect(screen.getByTestId("box")).toHaveAttribute("data-needs", "false");
  });
});
