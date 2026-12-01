import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { renderWithProviders } from "@/test/render";
import { Button } from "./ui/button";
import { DeferredMenu } from "./ui/deferred-menu";

// How many times the menus' code has loaded.
const menuCode = vi.hoisted(() => ({ loads: 0 }));
vi.mock("./ui/menu-entries", async (importOriginal) => {
  menuCode.loads += 1;
  return importOriginal();
});

function Appearance({ onPick }: { onPick: (mode: string) => void }) {
  const [mode, setMode] = useState("system");
  return (
    <DeferredMenu
      tooltip="Appearance"
      trigger={
        <Button variant="ghost" size="icon" aria-label="Appearance">
          A
        </Button>
      }
      align="end"
      entries={[
        { kind: "label", key: "mode", content: "Mode" },
        {
          kind: "radio",
          key: "modes",
          value: mode,
          onValueChange: (v) => {
            setMode(v);
            onPick(v);
          },
          options: [
            { value: "system", content: "System" },
            { value: "dark", content: "Dark" },
          ],
        },
        { kind: "separator", key: "below" },
        { kind: "item", key: "docs", link: true, content: <a href="/docs">Docs</a> },
      ]}
    />
  );
}

describe("deferred menus", () => {
  it("load their code only once someone reaches for one", async () => {
    // A copy of its own, whose menus haven't loaded anything yet.
    vi.resetModules();
    const { DeferredMenu: Menu } = await import("./ui/deferred-menu");
    const before = menuCode.loads;
    renderWithProviders(
      <Menu
        trigger={
          <Button variant="ghost" size="icon" aria-label="Help">
            ?
          </Button>
        }
        entries={[{ kind: "item", key: "docs", content: "Docs" }]}
      />,
    );
    // Nothing loads while the screen sits there.
    await new Promise((resolve) => setTimeout(resolve, 500));
    expect(menuCode.loads).toBe(before);

    await userEvent.hover(screen.getByRole("button", { name: "Help" }));
    await waitFor(() => expect(menuCode.loads).toBe(before + 1));
    await userEvent.click(screen.getByRole("button", { name: "Help" }));
    expect(await screen.findByRole("menuitem", { name: "Docs" })).toBeInTheDocument();
  });

  it("open when their button is first pressed, as menus", async () => {
    const pick = vi.fn();
    renderWithProviders(<Appearance onPick={pick} />);
    const button = screen.getByRole("button", { name: "Appearance" });
    // Until it is pressed, the button only says it opens a menu.
    expect(button).toHaveAttribute("aria-haspopup", "menu");
    expect(button).toHaveAttribute("aria-expanded", "false");
    expect(screen.queryByRole("menu")).not.toBeInTheDocument();

    await userEvent.click(button);
    expect(await screen.findByRole("menu")).toBeInTheDocument();
    expect(screen.getByRole("menuitemradio", { name: "System" })).toHaveAttribute(
      "aria-checked",
      "true",
    );
    expect(screen.getByRole("menuitem", { name: "Docs" })).toHaveAttribute("href", "/docs");
    await userEvent.click(screen.getByRole("menuitemradio", { name: "Dark" }));
    expect(pick).toHaveBeenCalledWith("dark");
    await waitFor(() => expect(screen.queryByRole("menu")).not.toBeInTheDocument());

    // From then on it is the menu itself.
    await userEvent.click(screen.getByRole("button", { name: "Appearance" }));
    expect(await screen.findByRole("menuitemradio", { name: "Dark" })).toHaveAttribute(
      "aria-checked",
      "true",
    );
  });

  it("open from the keyboard", async () => {
    renderWithProviders(<Appearance onPick={() => {}} />);
    const button = screen.getByRole("button", { name: "Appearance" });
    button.focus();
    await userEvent.keyboard("{Enter}");
    expect(await screen.findByRole("menu")).toBeInTheDocument();
    await waitFor(() =>
      expect(screen.getByRole("menu").contains(document.activeElement)).toBe(true),
    );
    await userEvent.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("menu")).not.toBeInTheDocument());
    expect(screen.getByRole("button", { name: "Appearance" })).toHaveFocus();
  });
});
