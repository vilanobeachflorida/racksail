import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";

// The test setup loads the menus' code before every test file, as a
// screen shown after the first one finds it loaded. These tests import the
// components afresh, before their code is there, as the first screen does.
async function fresh() {
  vi.resetModules();
  const testing = await import("@testing-library/react");
  const overlay = await import("./overlay");
  const { Button } = await import("./button");
  return { ...testing, overlay, Button };
}

describe("menus shown before their code has loaded", () => {
  it("keep their trigger and open from the keyboard once the code is there", async () => {
    const { render, screen, within, overlay, Button } = await fresh();
    const onSelect = vi.fn();
    render(
      <overlay.DropdownMenu>
        <overlay.DropdownMenuTrigger asChild>
          <Button>Actions</Button>
        </overlay.DropdownMenuTrigger>
        <overlay.DropdownMenuContent>
          <overlay.DropdownMenuItem onSelect={onSelect}>Restart</overlay.DropdownMenuItem>
        </overlay.DropdownMenuContent>
      </overlay.DropdownMenu>,
    );
    const trigger = screen.getByRole("button", { name: "Actions" });
    expect(trigger).toHaveAttribute("aria-haspopup", "menu");
    expect(trigger).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("menu")).toBeNull();
    trigger.focus();
    await userEvent.keyboard("{Enter}");
    const menu = await screen.findByRole("menu");
    await userEvent.click(within(menu).getByRole("menuitem", { name: "Restart" }));
    expect(onSelect).toHaveBeenCalled();
  });

  it("open from a click, and ask a controlled menu's owner to open it", async () => {
    const { render, screen, fireEvent, overlay, Button } = await fresh();
    const onOpenChange = vi.fn();
    render(
      <overlay.DropdownMenu open={false} onOpenChange={onOpenChange}>
        <overlay.DropdownMenuTrigger asChild>
          <Button>More</Button>
        </overlay.DropdownMenuTrigger>
        <overlay.DropdownMenuContent>
          <overlay.DropdownMenuItem>Rename</overlay.DropdownMenuItem>
        </overlay.DropdownMenuContent>
      </overlay.DropdownMenu>,
    );
    // Pressed before the menu's code is there, the trigger asks the menu's
    // owner to open it, which loads the code.
    fireEvent.pointerDown(screen.getByRole("button", { name: "More" }), { button: 0 });
    expect(onOpenChange).toHaveBeenCalledWith(true);
    expect(screen.queryByRole("menu")).toBeNull();
  });

  it("load their code once the browser is idle", async () => {
    const { render, screen, waitFor, overlay, Button } = await fresh();
    render(
      <overlay.DropdownMenu>
        <overlay.DropdownMenuTrigger asChild>
          <Button>Help</Button>
        </overlay.DropdownMenuTrigger>
        <overlay.DropdownMenuContent>
          <overlay.DropdownMenuItem>Shortcuts</overlay.DropdownMenuItem>
        </overlay.DropdownMenuContent>
      </overlay.DropdownMenu>,
    );
    // The menu's own trigger names the menu it controls once it opens.
    await waitFor(() => expect(screen.getByRole("button", { name: "Help" })).toHaveAttribute("id"));
    await userEvent.click(screen.getByRole("button", { name: "Help" }));
    expect(await screen.findByRole("menuitem", { name: "Shortcuts" })).toBeInTheDocument();
  });

  it("keep to their own code while another menu's has loaded", async () => {
    const { render, screen, act, waitFor, overlay, Button } = await fresh();
    function Menu({ name }: { name: string }) {
      return (
        <overlay.DropdownMenu>
          <overlay.DropdownMenuTrigger asChild>
            <Button>{name}</Button>
          </overlay.DropdownMenuTrigger>
          <overlay.DropdownMenuContent>
            <overlay.DropdownMenuItem>{name} item</overlay.DropdownMenuItem>
          </overlay.DropdownMenuContent>
        </overlay.DropdownMenu>
      );
    }
    const { rerender } = render(
      <>
        <Menu name="One" />
        <Menu name="Two" />
      </>,
    );
    // The code arrives for every menu, and they render again before each
    // has heard of it, as when something else on the screen changes.
    await act(async () => {
      await overlay.loadMenus();
      rerender(
        <>
          <Menu name="One" />
          <Menu name="Two" />
          <span>changed</span>
        </>,
      );
    });
    // Each then takes the menus' code as its own.
    await waitFor(() => expect(screen.getByRole("button", { name: "Two" })).toHaveAttribute("id"));
    await userEvent.click(screen.getByRole("button", { name: "Two" }));
    expect(await screen.findByRole("menuitem", { name: "Two item" })).toBeInTheDocument();
  });
});
