import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { shellMessages } from "@/lib/i18n";
import { axeTimeout, axeViolations } from "@/test/axe";
import { holdMenuExits, menuShown } from "@/test/menus";
import { fakeApi, json, renderShell } from "@/test/render";
import { docsURL } from "./topbar";

type Route = (request: Request) => Response;

const hits = [
  {
    title: "Backups: Policies",
    link: `${docsURL}modules/backups/#policies`,
    snippet: "A policy says what to back up … and how often.",
  },
  {
    title: "Backups: Restoring",
    link: `${docsURL}modules/backups/#restoring`,
    snippet: "Restore a site … from any archive.",
  },
];

const found: Route = (request) =>
  json({ items: new URL(request.url).searchParams.get("q") === "backups" ? hits : [] });

/** A panel without the assistant, whose documentation answers as given. */
async function shell(docs: Route = found) {
  const asked: string[] = [];
  const api = fakeApi({
    "GET /api/v1/jobs": () => json({ jobs: [] }),
    "GET /api/v1/events": () => json({ events: [] }),
    "GET /api/v1/kinds": () => json({ kinds: [] }),
    "GET /api/v1/operations": () => json({ operations: [] }),
    "GET /api/v1/search": () => json({ results: [] }),
    "GET /api/v1/docs": (request) => {
      asked.push(new URL(request.url).searchParams.get("q") ?? "");
      return docs(request);
    },
  });
  renderShell({ modules: [], messages: shellMessages, api });
  await screen.findByRole("navigation", { name: "Main" });
  return asked;
}

async function openFromHelp(user: ReturnType<typeof userEvent.setup>) {
  await user.click(screen.getByRole("button", { name: "Help" }));
  await user.click(await screen.findByRole("menuitem", { name: "Search the documentation" }));
  return screen.findByRole("dialog", { name: "Search the documentation" });
}

describe("the documentation's search", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  it("takes focus when it opens from the help menu by keyboard, and gives it back to Help when it closes", async () => {
    const user = userEvent.setup();
    const endExits = holdMenuExits();
    await shell();
    screen.getByRole("button", { name: "Help" }).focus();
    await user.keyboard("{Enter}");
    const item = await screen.findByRole("menuitem", { name: "Search the documentation" });
    for (let i = 0; i < 5 && document.activeElement !== item; i++) {
      await user.keyboard("{ArrowDown}");
    }
    expect(item).toHaveFocus();
    await user.keyboard("{Enter}");
    const dialog = await screen.findByRole("dialog", { name: "Search the documentation" });
    const field = within(dialog).getByRole("searchbox", { name: "What to look for" });
    await waitFor(() => expect(field).toHaveFocus());
    // The menu finishes closing once the dialog, which loads the first time
    // it opens, has taken focus.
    endExits();
    await waitFor(() => expect(menuShown()).toBe(false));
    await act(() => new Promise((resolve) => setTimeout(resolve, 20)));
    expect(field).toHaveFocus();
    // What is typed goes to the field, without clicking it first.
    await user.keyboard("backups");
    expect(field).toHaveValue("backups");
    expect(
      await within(dialog).findByRole("link", { name: "Backups: Policies" }),
    ).toBeInTheDocument();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    await waitFor(() => expect(screen.getByRole("button", { name: "Help" })).toHaveFocus());
  });

  it("opens from the help menu without the assistant, and leads to each section on the documentation site", async () => {
    const user = userEvent.setup();
    const asked = await shell();
    const dialog = await openFromHelp(user);
    expect(
      within(dialog).getByText("Type at least 2 characters to search the documentation."),
    ).toBeInTheDocument();
    await user.type(within(dialog).getByRole("searchbox", { name: "What to look for" }), "backups");
    const list = await within(dialog).findByRole("list", { name: "Sections that match" });
    const links = within(list).getAllByRole("link");
    expect(links.map((l) => l.textContent)).toEqual(["Backups: Policies", "Backups: Restoring"]);
    expect(links[0]).toHaveAttribute("href", hits[0]?.link);
    expect(links[0]).toHaveAttribute("target", "_blank");
    expect(within(list).getByText("Restore a site … from any archive.")).toBeInTheDocument();
    expect(
      within(dialog).getByRole("link", { name: "Open the documentation site" }),
    ).toHaveAttribute("href", docsURL);
    // The panel is asked once typing settles, as the resource search does.
    expect(asked).toEqual(["backups"]);
  });

  it("says when nothing matches, and when the search fails", async () => {
    const user = userEvent.setup();
    let broken = true;
    await shell(() =>
      broken
        ? json(
            {
              type: "about:blank",
              status: 503,
              code: "core.unavailable",
              params: { what: "The panel" },
            },
            503,
          )
        : json({ items: [] }),
    );
    const dialog = await openFromHelp(user);
    await user.type(within(dialog).getByRole("searchbox", { name: "What to look for" }), "zebras");
    expect(
      await within(dialog).findByText("The documentation couldn't be searched"),
    ).toBeInTheDocument();
    broken = false;
    await user.click(within(dialog).getByRole("button", { name: "Try again" }));
    expect(
      await within(dialog).findByText("Nothing in the documentation matches “zebras”"),
    ).toBeInTheDocument();
  });

  it("searches what the command bar has when nothing else matches, and opens from its settings too", async () => {
    const user = userEvent.setup();
    await shell();
    await user.keyboard("{Control>}k{/Control}");
    const bar = await screen.findByRole("dialog", { name: "Command bar" });
    const input = within(bar).getByRole("combobox");
    // What matches keeps Enter.
    await user.type(input, "appearance");
    expect(
      await within(bar).findByRole("option", { name: "Appearance Settings" }),
    ).toBeInTheDocument();
    expect(
      within(bar).queryByRole("option", { name: /^Search the documentation for/ }),
    ).not.toBeInTheDocument();
    await user.clear(input);
    await user.type(input, "backups");
    expect(within(bar).getByText("No pages or commands match.")).toBeInTheDocument();
    await user.click(
      await within(bar).findByRole("option", { name: "Search the documentation for “backups”" }),
    );
    const dialog = await screen.findByRole("dialog", { name: "Search the documentation" });
    expect(within(dialog).getByRole("searchbox", { name: "What to look for" })).toHaveValue(
      "backups",
    );
    expect(
      await within(dialog).findByRole("link", { name: "Backups: Policies" }),
    ).toBeInTheDocument();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());

    await user.keyboard("{Control>}k{/Control}");
    const again = await screen.findByRole("dialog", { name: "Command bar" });
    await user.click(within(again).getByRole("option", { name: "Search the documentation" }));
    const empty = await screen.findByRole("dialog", { name: "Search the documentation" });
    expect(within(empty).getByRole("searchbox", { name: "What to look for" })).toHaveValue("");
  });

  it("has no accessibility violations", { timeout: axeTimeout(1) }, async () => {
    const user = userEvent.setup();
    await shell();
    const dialog = await openFromHelp(user);
    await user.type(within(dialog).getByRole("searchbox", { name: "What to look for" }), "backups");
    await within(dialog).findByRole("list", { name: "Sections that match" });
    expect(await axeViolations()).toEqual([]);
  });
});
