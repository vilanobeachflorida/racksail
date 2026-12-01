import { act, fireEvent, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { renderWithProviders } from "@/test/render";
import { Button } from "./ui/button";
import { Dialog, DialogContent, DialogTitle } from "./ui/dialog";
import { placeTooltip, Tooltip, TooltipProvider } from "./ui/tooltip";

const view = { width: 1000, height: 800 };
const box = (left: number, top: number, width = 40, height = 40) => ({
  left,
  top,
  width,
  height,
  right: left + width,
  bottom: top + height,
});

describe("tooltips", () => {
  it("open at once on focus, and describe their control while they show", async () => {
    renderWithProviders(
      <Tooltip content="Jobs">
        <Button aria-label="Jobs">J</Button>
      </Tooltip>,
    );
    await userEvent.tab();
    const tooltip = screen.getByRole("tooltip");
    expect(tooltip).toHaveTextContent("Jobs");
    expect(screen.getByRole("button", { name: "Jobs" })).toHaveAttribute(
      "aria-describedby",
      tooltip.id,
    );
    await userEvent.tab();
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Jobs" })).not.toHaveAttribute("aria-describedby");
  });

  it("open on hover after their delay, and close when the pointer leaves", async () => {
    renderWithProviders(
      <TooltipProvider delayDuration={300}>
        <Tooltip content="Search">
          <Button aria-label="Search">S</Button>
        </Tooltip>
      </TooltipProvider>,
    );
    const button = screen.getByRole("button", { name: "Search" });
    await userEvent.hover(button);
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
    expect(await screen.findByRole("tooltip")).toHaveTextContent("Search");
    await userEvent.unhover(button);
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
  });

  it("stay closed once closed until the pointer leaves", async () => {
    renderWithProviders(
      <Tooltip content="Search">
        <Button aria-label="Search">S</Button>
      </Tooltip>,
    );
    const button = screen.getByRole("button", { name: "Search" });
    await userEvent.hover(button);
    expect(await screen.findByRole("tooltip")).toBeInTheDocument();
    await userEvent.keyboard("{Escape}");
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
    await userEvent.pointer({ target: button, coords: { clientX: 4, clientY: 4 } });
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();

    await userEvent.unhover(button);
    await userEvent.hover(button);
    expect(await screen.findByRole("tooltip")).toBeInTheDocument();
  });

  it("close on Escape, and when their control is pressed without opening again", async () => {
    renderWithProviders(
      <Tooltip content="Help">
        <Button aria-label="Help">?</Button>
      </Tooltip>,
    );
    await userEvent.tab();
    expect(screen.getByRole("tooltip")).toBeInTheDocument();
    await userEvent.keyboard("{Escape}");
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();

    await userEvent.click(screen.getByRole("button", { name: "Help" }));
    expect(screen.getByRole("button", { name: "Help" })).toHaveFocus();
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
  });

  it("close on Escape before the dialog they show over", async () => {
    renderWithProviders(
      <Dialog defaultOpen>
        <DialogContent aria-describedby={undefined}>
          <DialogTitle>Share</DialogTitle>
          <Tooltip content="Copy the link">
            <Button aria-label="Copy the link">C</Button>
          </Tooltip>
        </DialogContent>
      </Dialog>,
    );
    const copy = await screen.findByRole("button", { name: "Copy the link" });
    act(() => copy.focus());
    expect(screen.getByRole("tooltip")).toHaveTextContent("Copy the link");

    await userEvent.keyboard("{Escape}");
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
    expect(screen.getByRole("dialog", { name: "Share" })).toBeInTheDocument();

    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  });

  it("leave Escape to the dialog when they have nothing to say", async () => {
    renderWithProviders(
      <Dialog defaultOpen>
        <DialogContent aria-describedby={undefined}>
          <DialogTitle>Share</DialogTitle>
          <Tooltip content="">
            <Button aria-label="Copy the link">C</Button>
          </Tooltip>
        </DialogContent>
      </Dialog>,
    );
    const copy = await screen.findByRole("button", { name: "Copy the link" });
    act(() => copy.focus());
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  });

  it("don't open for touch", async () => {
    renderWithProviders(
      <Tooltip content="Theme">
        <Button aria-label="Theme">T</Button>
      </Tooltip>,
    );
    fireEvent.pointerMove(screen.getByRole("button", { name: "Theme" }), { pointerType: "touch" });
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(screen.queryByRole("tooltip")).not.toBeInTheDocument();
  });

  it("show one at a time, and the next at once after one closes", async () => {
    renderWithProviders(
      <TooltipProvider delayDuration={300}>
        <Tooltip content="Jobs">
          <Button aria-label="Jobs">J</Button>
        </Tooltip>
        <Tooltip content="Assistant">
          <Button aria-label="Assistant">A</Button>
        </Tooltip>
      </TooltipProvider>,
    );
    await userEvent.hover(screen.getByRole("button", { name: "Jobs" }));
    expect(await screen.findByRole("tooltip")).toHaveTextContent("Jobs");
    await userEvent.hover(screen.getByRole("button", { name: "Assistant" }));
    await waitFor(() => expect(screen.getAllByRole("tooltip")).toHaveLength(1));
    expect(screen.getByRole("tooltip")).toHaveTextContent("Assistant");
  });
});

describe("where tooltips go", () => {
  it("on the side asked for, centred on their control", () => {
    expect(placeTooltip(box(480, 400), { width: 100, height: 20 }, "top", view)).toEqual({
      side: "top",
      top: 374,
      left: 450,
    });
    expect(placeTooltip(box(480, 400), { width: 100, height: 20 }, "right", view)).toEqual({
      side: "right",
      top: 410,
      left: 526,
    });
  });

  it("on the opposite side when theirs has no room", () => {
    expect(placeTooltip(box(480, 4), { width: 100, height: 20 }, "top", view).side).toBe("bottom");
    expect(placeTooltip(box(950, 400), { width: 100, height: 20 }, "right", view)).toMatchObject({
      side: "left",
      left: 844,
    });
  });

  it("inside the window", () => {
    expect(placeTooltip(box(0, 400), { width: 200, height: 20 }, "top", view).left).toBe(8);
    expect(placeTooltip(box(960, 400), { width: 200, height: 20 }, "bottom", view).left).toBe(792);
  });
});
