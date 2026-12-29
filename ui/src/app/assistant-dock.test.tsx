import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Sparkles } from "lucide-react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { shellMessages } from "@/lib/i18n";
import type { AssistantPanelProps, ModuleUI } from "@/modules/types";
import { renderShell } from "@/test/render";
import { dockQuery } from "./shell-state";

// The code of the dock's frame and of the phones' sheet arrives when each
// test says so, as it would over a slow network.
const held = vi.hoisted(() => {
  const hold = () => {
    let release = () => {};
    const arrived = new Promise<void>((resolve) => {
      release = resolve;
    });
    return { arrived, release };
  };
  return { dock: hold(), sheet: hold() };
});

vi.mock("./assistant-dock-content", async (actual) => {
  await held.dock.arrived;
  return actual();
});

vi.mock("./assistant-sheet", async (actual) => {
  await held.sheet.arrived;
  return actual();
});

const realMatchMedia = window.matchMedia;
afterEach(() => {
  window.matchMedia = realMatchMedia;
});

function Panel({ onClose }: AssistantPanelProps) {
  return (
    <div>
      <h2>How can I help?</h2>
      <button type="button" onClick={onClose}>
        Done
      </button>
      <div data-slot="terminal">
        <textarea aria-label="Terminal" />
      </div>
    </div>
  );
}

function assistantModule(panel: () => Promise<{ default: typeof Panel }>): ModuleUI {
  return {
    id: "ai",
    name: { id: "ai.name" },
    description: { id: "ai.description" },
    icon: Sparkles,
    assistant: { panel },
  };
}

const messages = {
  ...shellMessages,
  "ai.name": "Assistant",
  "ai.description": "Answers questions about the server.",
};

describe("the assistant's panel", () => {
  it("loads beside the frame of a dock left open, not after it", async () => {
    window.matchMedia = (query: string) =>
      ({
        ...realMatchMedia(query),
        matches: query === dockQuery || query === "(min-width: 48rem)",
      }) as MediaQueryList;
    const panel = vi.fn(async () => ({ default: Panel }));
    renderShell({ modules: [assistantModule(panel)], messages });
    const dock = await screen.findByRole("complementary", { name: "Assistant" });
    // The frame's code is still on its way, and the panel's is already asked for.
    expect(within(dock).getByRole("status", { name: "Loading the assistant" })).toBeInTheDocument();
    expect(panel).toHaveBeenCalledTimes(1);
    await act(async () => held.dock.release());
    expect(
      await within(dock).findByRole("heading", { name: "How can I help?" }),
    ).toBeInTheDocument();
    // The panel uses the load that started early rather than another.
    expect(panel).toHaveBeenCalledTimes(1);
  });

  it("loads beside the phones' sheet as it first opens", async () => {
    const user = userEvent.setup();
    const panel = vi.fn(async () => ({ default: Panel }));
    renderShell({ modules: [assistantModule(panel)], messages });
    await user.click(await screen.findByRole("button", { name: "Open the assistant" }));
    expect(panel).toHaveBeenCalledTimes(1);
    await act(async () => held.sheet.release());
    const sheet = await screen.findByRole("dialog", { name: "Assistant" });
    expect(
      await within(sheet).findByRole("heading", { name: "How can I help?" }),
    ).toBeInTheDocument();
    expect(panel).toHaveBeenCalledTimes(1);
    // Escape closes it, but in a terminal the key is the program's.
    await user.click(within(sheet).getByRole("textbox", { name: "Terminal" }));
    await user.keyboard("{Escape}");
    expect(screen.getByRole("dialog", { name: "Assistant" })).toBeInTheDocument();
    within(sheet).getByRole("button", { name: "Done" }).focus();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Assistant" })).toBeNull());
  });
});
