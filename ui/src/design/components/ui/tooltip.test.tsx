import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

// The test setup loads the tooltips' code ahead of every test; each test
// here gets the module afresh, before it has.
async function beforeTheCode() {
  vi.resetModules();
  return await import("./tooltip");
}

describe("a tooltip", () => {
  it("shows its button as it is until the tooltips' code loads, then keeps the focus it had", async () => {
    const { Tooltip, TooltipProvider } = await beforeTheCode();
    render(
      <TooltipProvider delayDuration={0}>
        <Tooltip content="Jobs">
          <button type="button" aria-label="Jobs">
            J
          </button>
        </Tooltip>
      </TooltipProvider>,
    );
    const plain = screen.getByRole("button", { name: "Jobs" });
    expect(plain).not.toHaveAttribute("data-state");
    expect(screen.queryByRole("tooltip")).toBeNull();

    // Focusing the button loads the code; the button that takes its place
    // has the focus, and shows the tooltip, as focus does.
    await userEvent.tab();
    expect(await screen.findByRole("tooltip")).toHaveTextContent("Jobs");
    const loaded = screen.getByRole("button", { name: "Jobs" });
    expect(loaded).not.toBe(plain);
    expect(loaded).toHaveFocus();
  });

  it("shows once its code has loaded when the pointer is on its button", async () => {
    const { Tooltip, TooltipProvider } = await beforeTheCode();
    render(
      <TooltipProvider delayDuration={0}>
        <Tooltip content="Appearance">
          <button type="button" aria-label="Appearance">
            A
          </button>
        </Tooltip>
      </TooltipProvider>,
    );
    await userEvent.hover(screen.getByRole("button", { name: "Appearance" }));
    expect(await screen.findByRole("tooltip")).toHaveTextContent("Appearance");
  });

  it("lets a press under way when the code arrives finish on the button it began on", async () => {
    const { Tooltip, TooltipProvider, loadTooltips } = await beforeTheCode();
    const pressed = vi.fn();
    render(
      <TooltipProvider delayDuration={0}>
        <Tooltip content="Save">
          <button type="button" onClick={pressed}>
            Save
          </button>
        </Tooltip>
      </TooltipProvider>,
    );
    const plain = screen.getByRole("button", { name: "Save" });
    fireEvent.pointerDown(plain, { pointerId: 1 });
    await act(() => loadTooltips());
    expect(screen.getByRole("button", { name: "Save" })).toBe(plain);
    fireEvent.pointerUp(plain, { pointerId: 1 });
    fireEvent.click(plain);
    expect(pressed).toHaveBeenCalledTimes(1);
    // Once the press is over, the tooltip's button takes the plain one's place.
    await waitFor(() => expect(screen.getByRole("button", { name: "Save" })).not.toBe(plain));
    await userEvent.click(screen.getByRole("button", { name: "Save" }));
    expect(pressed).toHaveBeenCalledTimes(2);
  });

  it("shows the next tooltip at once right after one closed, and waits again later", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const { Tooltip, TooltipProvider, loadTooltips } = await beforeTheCode();
      await act(() => loadTooltips());
      const user = userEvent.setup({ advanceTimers: vi.advanceTimersByTime });
      render(
        <TooltipProvider delayDuration={500} skipDelayDuration={300}>
          <Tooltip content="Back">
            <button type="button">B</button>
          </Tooltip>
          <Tooltip content="Forward">
            <button type="button">F</button>
          </Tooltip>
        </TooltipProvider>,
      );
      await user.hover(screen.getByRole("button", { name: "B" }));
      expect(screen.queryByRole("tooltip")).toBeNull();
      await act(() => vi.advanceTimersByTimeAsync(600));
      expect(screen.getByRole("tooltip")).toHaveTextContent("Back");

      // Straight on to the next button: no wait.
      await user.hover(screen.getByRole("button", { name: "F" }));
      await act(() => vi.advanceTimersByTimeAsync(10));
      expect(screen.getByRole("tooltip")).toHaveTextContent("Forward");

      // Closed for longer than the skip lasts, the next waits again.
      await user.keyboard("{Escape}");
      expect(screen.queryByRole("tooltip")).toBeNull();
      await act(() => vi.advanceTimersByTimeAsync(400));
      await user.hover(screen.getByRole("button", { name: "B" }));
      await act(() => vi.advanceTimersByTimeAsync(10));
      expect(screen.queryByRole("tooltip")).toBeNull();
      await act(() => vi.advanceTimersByTimeAsync(600));
      expect(screen.getByRole("tooltip")).toHaveTextContent("Back");
    } finally {
      vi.useRealTimers();
    }
  });
});
