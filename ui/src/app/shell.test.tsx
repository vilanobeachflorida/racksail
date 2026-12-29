import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { Globe, Plus, Sparkles } from "lucide-react";
import { afterEach, describe, expect, it, onTestFinished, vi } from "vitest";
import { horizontalLogo, mark } from "@/design/brand";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from "@/design/components/ui/dialog";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import { builtinTheme } from "@/design/theme/spec";
import { ApiError } from "@/lib/api/client";
import type { TimelineEvent } from "@/lib/events";
import { shellMessages } from "@/lib/i18n";
import type { AssistantPanelProps, ModuleUI } from "@/modules/types";
import { axeTimeout, axeViolations } from "@/test/axe";
import { allowConsole } from "@/test/console";
import { fakeApi, fakeLive, json, renderShell } from "@/test/render";
import { dockQuery } from "./shell-state";

const realMatchMedia = window.matchMedia;
afterEach(() => {
  window.matchMedia = realMatchMedia;
});

/** Makes the given media queries match, as on a screen of that size. */
function matchMediaQueries(...matching: string[]) {
  window.matchMedia = (query: string) =>
    ({ ...realMatchMedia(query), matches: matching.includes(query) }) as MediaQueryList;
}
const desktop = ["(min-width: 48rem)", dockQuery];

function AssistantPanel({ question, questionId, onClose }: AssistantPanelProps) {
  return (
    <div className="flex flex-col gap-2 p-4">
      <h2>How can I help?</h2>
      {question ? <p>{`Asked: ${question} (${questionId})`}</p> : null}
      <button type="button" onClick={onClose}>
        Done
      </button>
    </div>
  );
}

const ai: ModuleUI = {
  id: "ai",
  name: { id: "ai.name" },
  description: { id: "ai.description" },
  icon: Sparkles,
  assistant: {
    panel: async () => ({ default: AssistantPanel }),
    slashCommands: [{ name: "explain", description: { id: "ai.explain" } }],
  },
};

const web: ModuleUI = {
  id: "web",
  name: { id: "web.name" },
  description: { id: "web.description" },
  icon: Globe,
  nav: [{ id: "sites", label: { id: "web.sites" }, icon: Globe, to: "/sites" }],
  routes: [
    {
      path: "/sites",
      title: { id: "web.sites" },
      screen: async () => ({
        default: () => (
          <div>
            <h1>All sites</h1>
            <label>
              Site name
              <input />
            </label>
          </div>
        ),
      }),
    },
  ],
  commands: [
    {
      id: "new-site",
      label: { id: "web.newSite" },
      icon: Plus,
      shortcut: "mod+shift+n",
      start: true,
      run: ({ navigate }) => navigate("/web/sites"),
    },
  ],
};

// A screen that only shows things: nothing on it takes focus.
const report: ModuleUI = {
  id: "monitoring",
  name: { id: "monitoring.name" },
  description: { id: "monitoring.description" },
  icon: Globe,
  routes: [
    {
      path: "/",
      title: { id: "monitoring.name" },
      screen: async () => ({
        default: () => (
          <div>
            <h1>Uptime report</h1>
            <p>How the server did this month, at length.</p>
          </div>
        ),
      }),
    },
  ],
};

const messages = {
  ...shellMessages,
  "monitoring.name": "Uptime report",
  "monitoring.description": "How the server did.",
  "ai.name": "Assistant",
  "ai.description": "Answers questions about the server.",
  "ai.explain": "Explain what's on the screen",
  "web.name": "Web hosting",
  "web.description": "Sites.",
  "web.sites": "Sites",
  "web.newSite": "Create a site",
};

const api = fakeApi({
  "GET /api/v1/health": () => json({ status: "ok", checks: [] }),
  "GET /api/v1/version": () =>
    json({
      version: "1.2.3",
      channel: "stable",
      goVersion: "go1.27.0",
      os: "linux",
      arch: "arm64",
    }),
  "GET /api/v1/jobs": () => json({ jobs: [] }),
  "GET /api/v1/events": () => json({ events: [] }),
});

async function shell(options: Partial<Parameters<typeof renderShell>[0]> = {}) {
  const result = renderShell({ modules: [web], messages, api, ...options });
  await screen.findByRole("navigation", { name: "Main" });
  return result;
}

describe("the command bar", () => {
  it("goes to pages and runs module commands", async () => {
    const user = userEvent.setup();
    await shell();
    await user.keyboard("{Control>}k{/Control}");
    const bar = await screen.findByRole("dialog", { name: "Command bar" });
    await user.type(within(bar).getByPlaceholderText("Go to a page or run a command"), "sites");
    await user.keyboard("{Enter}");
    expect(await screen.findByRole("heading", { name: "All sites" })).toBeInTheDocument();
    expect(screen.queryByRole("dialog", { name: "Command bar" })).not.toBeInTheDocument();

    await user.click(
      screen.getAllByRole("button", { name: "Search or run a command" })[0] as HTMLElement,
    );
    await user.type(
      await screen.findByPlaceholderText("Go to a page or run a command"),
      "settings",
    );
    await user.click(screen.getByRole("option", { name: "Settings" }));
    expect(await screen.findByRole("heading", { level: 1, name: "Settings" })).toBeInTheDocument();
  });

  it("changes the appearance", async () => {
    const user = userEvent.setup();
    await shell();
    await user.keyboard("{Control>}k{/Control}");
    await user.click(await screen.findByRole("option", { name: "Use dark mode" }));
    expect(document.documentElement).toHaveAttribute("data-theme", "dark");
    await user.keyboard("{Control>}k{/Control}");
    expect(await screen.findByRole("option", { name: "Use light mode" })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "Use dark mode" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("option", { name: "Turn high contrast on" }));
    expect(document.documentElement).toHaveAttribute("data-contrast", "high");
    expect(JSON.parse(window.localStorage.getItem("racksail.preferences") ?? "{}")).toMatchObject({
      mode: "dark",
      contrast: "high",
    });
  });

  it("closes with the shortcut that opens it", async () => {
    const user = userEvent.setup();
    await shell();
    await user.keyboard("{Control>}k{/Control}");
    await waitFor(() => expect(screen.getByRole("combobox")).toHaveFocus());
    await user.keyboard("{Control>}k{/Control}");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  });

  it("says when nothing matches", async () => {
    const user = userEvent.setup();
    await shell();
    await user.keyboard("{Control>}k{/Control}");
    await user.type(await screen.findByPlaceholderText("Go to a page or run a command"), "zzzz");
    expect(screen.getByText("No pages or commands match.")).toBeInTheDocument();
    await user.keyboard("{Escape}");
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
  });
});

describe("keyboard shortcuts", () => {
  it("go places with key sequences, but not while typing", async () => {
    const user = userEvent.setup();
    await shell();
    await user.keyboard("gs");
    expect(await screen.findByRole("heading", { level: 1, name: "Settings" })).toBeInTheDocument();
    await user.keyboard("gh");
    expect(await screen.findByRole("heading", { level: 1, name: "Home" })).toBeInTheDocument();

    await user.keyboard("{Control>}{Shift>}n{/Shift}{/Control}");
    const heading = await screen.findByRole("heading", { name: "All sites" });
    // The page has settled once focus has moved to it; typing sooner is for
    // the tests of going to another page.
    await waitFor(() => expect(heading).toHaveFocus());
    const field = screen.getByRole("textbox", { name: "Site name" });
    await user.type(field, "gs");
    expect(field).toHaveValue("gs");
    expect(screen.getByRole("heading", { name: "All sites" })).toBeInTheDocument();
  });

  it("are listed in the shortcut help, with the modules' own", async () => {
    const user = userEvent.setup();
    await shell();
    await user.keyboard("?");
    const help = await screen.findByRole("dialog", { name: "Keyboard shortcuts" });
    expect(within(help).getByText("Open the command bar").nextElementSibling).toHaveTextContent(
      "CtrlK",
    );
    expect(within(help).getByText("Create a site").nextElementSibling).toHaveTextContent(
      "CtrlShiftN",
    );
    // The assistant's shortcut only shows while there is one.
    expect(within(help).queryByText("Open or close the assistant")).not.toBeInTheDocument();
  });

  it("open the jobs drawer", async () => {
    const user = userEvent.setup();
    await shell();
    await user.keyboard("{Control>}j{/Control}");
    const jobs = await screen.findByRole("dialog", { name: "Jobs" });
    expect(await within(jobs).findByText("No jobs yet")).toBeInTheDocument();
  });
});

describe("going to another page", () => {
  // A page that puts focus in its first field itself, as a form may.
  const forms: ModuleUI = {
    ...web,
    routes: [
      {
        path: "/sites/new",
        title: { id: "web.newSite" },
        screen: async () => ({
          default: () => (
            <div>
              <h1>New site</h1>
              <label>
                Site name
                <input ref={(input) => input?.focus()} />
              </label>
            </div>
          ),
        }),
      },
    ],
  };

  it("moves focus to the new page's heading and announces it", async () => {
    const user = userEvent.setup();
    await shell();
    await user.keyboard("gs");
    const heading = await screen.findByRole("heading", { level: 1, name: "Settings" });
    await waitFor(() => expect(heading).toHaveFocus());
    expect(screen.getByText("Settings · Racksail")).toHaveAttribute("aria-live", "polite");
  });

  it("leaves focus in a dialog the new page opens, which shows nothing to fix yet", async () => {
    // A page that opens its form in a dialog as it shows, as a link with
    // ?new=1 asks the accounts' screen to.
    const asked: ModuleUI = {
      ...web,
      routes: [
        {
          path: "/sites/new",
          title: { id: "web.newSite" },
          screen: async () => ({
            default: () => (
              <div>
                <h1>Sites</h1>
                <Dialog open>
                  <DialogContent>
                    <DialogTitle>New site</DialogTitle>
                    <DialogDescription>Its name comes first.</DialogDescription>
                    <Form>
                      <Field label="Site name">
                        <Input required autoFocus />
                      </Field>
                    </Form>
                  </DialogContent>
                </Dialog>
              </div>
            ),
          }),
        },
      ],
    };
    const { router } = await shell({ modules: [asked] });
    await act(() => router.navigate({ to: "/web/sites/new" }));
    const dialog = await screen.findByRole("dialog", { name: "New site" });
    const field = within(dialog).getByRole("textbox", { name: "Site name" });
    // The page is announced once the shell would have moved focus.
    expect(await screen.findByText("Create a site · Racksail")).toHaveAttribute(
      "aria-live",
      "polite",
    );
    expect(field).toHaveFocus();
    expect(field).not.toHaveAttribute("aria-invalid");
    expect(within(dialog).queryByRole("alert")).not.toBeInTheDocument();
  });

  it("takes focus from a dialog on its way out, as the command bar is once it has gone somewhere", async () => {
    const { router } = await shell();
    // What a dialog that closes as the new page shows leaves while it
    // fades, outside the content, with focus still in it.
    const closing = document.createElement("div");
    closing.setAttribute("role", "dialog");
    closing.setAttribute("data-state", "closed");
    const search = document.createElement("input");
    closing.append(search);
    document.body.append(closing);
    onTestFinished(() => closing.remove());
    search.focus();
    await act(() => router.navigate({ to: "/settings" }));
    expect(await screen.findByText("Settings · Racksail")).toHaveAttribute("aria-live", "polite");
    expect(screen.getByRole("heading", { level: 1, name: "Settings" })).toHaveFocus();
  });

  it("leaves focus where the page put it, so nothing typed there is lost", async () => {
    const user = userEvent.setup();
    const { router } = await shell({ modules: [forms] });
    await act(() => router.navigate({ to: "/web/sites/new" }));
    const field = await screen.findByRole("textbox", { name: "Site name" });
    // The page is announced once the shell would have moved focus.
    expect(await screen.findByText("Create a site · Racksail")).toHaveAttribute(
      "aria-live",
      "polite",
    );
    expect(field).toHaveFocus();
    await user.keyboard("gs");
    expect(field).toHaveValue("gs");
    expect(screen.getByRole("heading", { level: 1, name: "New site" })).toBeInTheDocument();
  });
});

describe("scrolling the content with the keyboard", () => {
  afterEach(() => {
    vi.restoreAllMocks();
  });

  /** Makes the content hold more than it shows, as a long page does; nothing is laid out here. */
  function longPage() {
    vi.spyOn(HTMLElement.prototype, "scrollHeight", "get").mockImplementation(function (
      this: HTMLElement,
    ) {
      return this.id === "content" ? 2400 : 0;
    });
    vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockImplementation(function (
      this: HTMLElement,
    ) {
      return this.id === "content" ? 600 : 0;
    });
  }

  /** Waits for the frame the content checks itself in. */
  const frame = () => new Promise((resolve) => requestAnimationFrame(resolve));

  it("lets a long page that only shows things take focus, with a ring around it", async () => {
    longPage();
    await shell({ modules: [web, report], path: "/monitoring" });
    await screen.findByRole("heading", { level: 1, name: "Uptime report" });
    const main = screen.getByRole("main");
    await waitFor(() => expect(main).toHaveAttribute("tabindex", "0"));
    expect(main).toHaveClass("focus-visible:focus-ring-inset");
  });

  it("keeps the content out of the Tab order when something on the page takes focus", async () => {
    longPage();
    await shell({ path: "/web/sites" });
    await screen.findByRole("heading", { level: 1, name: "All sites" });
    await frame();
    await frame();
    const main = screen.getByRole("main");
    expect(main).toHaveAttribute("tabindex", "-1");
    expect(main).not.toHaveClass("focus-visible:focus-ring-inset");
  });
});

describe("the assistant dock", () => {
  it("sits beside the content on wide screens and can be resized and closed", async () => {
    matchMediaQueries(...desktop);
    const user = userEvent.setup();
    await shell({ modules: [web, ai] });
    const dock = screen.getByRole("complementary", { name: "Assistant" });
    expect(
      await within(dock).findByRole("heading", { name: "How can I help?" }),
    ).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Skip to the assistant" })).toHaveAttribute(
      "href",
      "#assistant",
    );

    const handle = within(dock).getByRole("separator", { name: "Resize the assistant" });
    expect(handle).toHaveAttribute("aria-valuenow", "33");
    handle.focus();
    await user.keyboard("{ArrowLeft}");
    expect(handle).toHaveAttribute("aria-valuenow", "34");
    await user.keyboard("{Shift>}{ArrowRight}{/Shift}");
    expect(handle).toHaveAttribute("aria-valuenow", "29");
    await user.keyboard("{End}");
    expect(handle).toHaveAttribute("aria-valuenow", "50");
    await user.keyboard("{Home}");
    expect(handle).toHaveAttribute("aria-valuenow", "20");
    expect(JSON.parse(window.localStorage.getItem("racksail.shell.dock") ?? "{}")).toEqual({
      open: true,
      width: 0.2,
    });

    const toggle = screen.getByRole("button", { name: "Close the assistant" });
    expect(toggle).toHaveAttribute("aria-pressed", "true");
    await user.click(toggle);
    expect(screen.queryByRole("complementary", { name: "Assistant" })).not.toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Open the assistant" })).toHaveAttribute(
      "aria-pressed",
      "false",
    );
    await user.keyboard("{Control>}.{/Control}");
    expect(await screen.findByRole("complementary", { name: "Assistant" })).toBeInTheDocument();
  });

  it("takes questions and slash commands from the command bar", async () => {
    matchMediaQueries(...desktop);
    const user = userEvent.setup();
    await shell({ modules: [web, ai] });
    await user.keyboard("{Control>}k{/Control}");
    const input = await screen.findByPlaceholderText(
      "Go to a page, run a command or ask a question",
    );
    await user.type(input, "why is mail slow");
    expect(
      screen.getByRole("option", { name: "Ask the assistant: why is mail slow" }),
    ).toHaveAttribute("aria-selected", "true");
    await user.keyboard("{Enter}");
    const dock = screen.getByRole("complementary", { name: "Assistant" });
    expect(await within(dock).findByText("Asked: why is mail slow (1)")).toBeInTheDocument();

    await user.keyboard("{Control>}k{/Control}");
    await user.type(await screen.findByPlaceholderText(/ask a question/), "/ex");
    expect(screen.queryByRole("option", { name: "Settings" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("option", { name: "/explain Explain what's on the screen" }));
    expect(await within(dock).findByText("Asked: /explain (2)")).toBeInTheDocument();
  });

  it("opens as a sheet on phones only when asked to", async () => {
    const user = userEvent.setup();
    await shell({ modules: [web, ai] });
    expect(screen.queryByRole("dialog", { name: "Assistant" })).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Skip to the assistant" })).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Open the assistant" }));
    const sheet = await screen.findByRole("dialog", { name: "Assistant" });
    // The assistant's own button is the only one that closes it.
    expect(within(sheet).queryByRole("button", { name: "Close" })).not.toBeInTheDocument();
    await user.click(await within(sheet).findByRole("button", { name: "Done" }));
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Assistant" })).not.toBeInTheDocument(),
    );
    // Closing the sheet doesn't close the dock for wide screens.
    expect(window.localStorage.getItem("racksail.shell.dock")).toBeNull();
  });

  it("isn't there while the assistant module is off", async () => {
    matchMediaQueries(...desktop);
    const user = userEvent.setup();
    await shell({ modules: [web, ai], states: { ai: "off" } });
    expect(screen.queryByRole("complementary", { name: "Assistant" })).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /the assistant/ })).not.toBeInTheDocument();
    await user.keyboard("{Control>}.{/Control}");
    expect(screen.queryByRole("complementary", { name: "Assistant" })).not.toBeInTheDocument();
    await user.keyboard("{Control>}k{/Control}");
    expect(await screen.findByPlaceholderText("Go to a page or run a command")).toBeInTheDocument();
  });
});

describe("the home screen", () => {
  const event = (id: string, extra: Partial<TimelineEvent>): TimelineEvent => ({
    id,
    type: "web.site.created",
    time: new Date(Date.now() - 120_000).toISOString(),
    severity: "info",
    scope: { level: "account", id: "acct_1" },
    message: "Created the site example.com",
    ...extra,
  });

  it("offers the modules' actions and the command bar", async () => {
    const user = userEvent.setup();
    await shell();
    const actions = screen.getByRole("region", { name: "Quick actions" });
    await user.click(within(actions).getByRole("button", { name: "Create a site" }));
    expect(await screen.findByRole("heading", { name: "All sites" })).toBeInTheDocument();
    await user.click(
      within(screen.getByRole("navigation", { name: "Main" })).getByRole("link", { name: "Home" }),
    );
    await user.click(
      within(await screen.findByRole("region", { name: "Quick actions" })).getByRole("button", {
        name: "Search or run a command",
      }),
    );
    expect(await screen.findByRole("dialog", { name: "Command bar" })).toBeInTheDocument();
  });

  it("offers what modules start, each module's first in turn, and none of where they go", async () => {
    const command = (id: string, start = false) => ({
      id,
      label: { id: `test.${id}` },
      ...(start ? { start } : {}),
      run: () => {},
    });
    const module = (id: ModuleUI["id"], commands: ReturnType<typeof command>[]): ModuleUI => ({
      id,
      name: { id: `test.${id}` },
      description: { id: `test.${id}` },
      icon: Globe,
      commands,
    });
    const words = [
      "network",
      "web",
      "mail",
      "dns",
      "addresses",
      "keep",
      "new-site",
      "sites",
      "new-domain",
      "new-mailbox",
      "new-zone",
    ];
    renderShell({
      modules: [
        module("network", [command("addresses"), command("keep")]),
        module("web", [command("new-site", true), command("sites")]),
        module("mail", [command("new-domain", true), command("new-mailbox", true)]),
        module("dns", [command("new-zone", true)]),
      ],
      messages: {
        ...messages,
        ...Object.fromEntries(words.map((w) => [`test.${w}`, `Do ${w}`])),
      },
      api,
    });
    const card = await screen.findByRole("region", { name: "Quick actions" });
    await within(card).findByRole("button", { name: "Do new-site" });
    const buttons = within(card).getAllByRole("button");
    expect(buttons.map((b) => b.textContent)).toEqual([
      "Do new-site",
      "Do new-domain",
      "Do new-zone",
      "Do new-mailbox",
      "Search or run a command",
    ]);
    // A long label wraps inside its button rather than running out of it.
    for (const button of buttons) {
      expect(button).toHaveClass("whitespace-normal", "h-auto");
    }
  });

  it("shows recent activity in the user's language as it happens", async () => {
    const { live, sources } = fakeLive();
    const events = fakeApi({
      "GET /api/v1/events": () =>
        json({
          events: [
            event("evt_2", {
              type: "core.changeset.failed",
              severity: "error",
              message: "Applying Create example.com failed",
              data: { title: "Create example.com", resources: ["site_01"] },
              actor: { type: "user", name: "Ana", source: "ui" },
            }),
            event("evt_1", {}),
          ],
        }),
      "GET /api/v1/jobs": () => json({ jobs: [] }),
    });
    await shell({ api: events, live });
    const activity = screen.getByRole("region", { name: "Recent activity" });
    const items = await within(activity).findAllByRole("listitem");
    expect(items.map((li) => li.textContent)).toEqual([
      "Error: Couldn't apply: Create example.com2 minutes ago by Ana",
      "Info: Created the site example.com2 minutes ago",
    ]);

    const stream = sources.find((s) => s.url === "/api/v1/events/stream");
    act(() =>
      stream?.emit(
        "event",
        event("evt_3", { type: "core.panel.started", severity: "notice", message: "Started" }),
      ),
    );
    expect(await within(activity).findByText("The panel started.")).toBeInTheDocument();
    expect(within(activity).getAllByRole("listitem")).toHaveLength(3);
  });

  it("shows a line for each change, which its change set's event sums up", async () => {
    const { live, sources } = fakeLive();
    let asked = new URLSearchParams();
    const applied = (id: string, changeSet: string, title: string) =>
      event(id, {
        type: "core.changeset.applied",
        changeSet,
        message: `Applied: ${title}`,
        data: { title, resources: [] },
      });
    const events = fakeApi({
      "GET /api/v1/events": (request) => {
        asked = new URL(request.url).searchParams;
        return json({ events: [applied("evt_1", "chg_1", "Create backup destination")] });
      },
      "GET /api/v1/jobs": () => json({ jobs: [] }),
    });
    await shell({ api: events, live });
    const activity = screen.getByRole("region", { name: "Recent activity" });
    expect(
      await within(activity).findByText("Applied: Create backup destination"),
    ).toBeInTheDocument();
    expect(asked.get("summary")).toBe("true");

    const stream = sources.find((s) => s.url === "/api/v1/events/stream");
    act(() => {
      stream?.emit(
        "event",
        event("evt_2", {
          subject: "site_02",
          kind: "web.site",
          changeSet: "chg_2",
          message: "Site example.org created.",
        }),
      );
      stream?.emit("event", applied("evt_3", "chg_2", "Create site"));
      stream?.emit(
        "event",
        event("evt_4", {
          type: "web.site.failed",
          severity: "error",
          subject: "site_03",
          kind: "web.site",
          changeSet: "chg_3",
          message: "The disk is full.",
        }),
      );
    });
    expect(await within(activity).findByText("Applied: Create site")).toBeInTheDocument();
    expect(within(activity).getByText("The disk is full.")).toBeInTheDocument();
    expect(within(activity).queryByText("Site example.org created.")).not.toBeInTheDocument();
    expect(within(activity).getAllByRole("listitem")).toHaveLength(3);
  });

  it("explains an empty timeline, and leaves it out for people who can't read it", async () => {
    const { unmount } = await shell();
    expect(await screen.findByText("Nothing has happened yet")).toBeInTheDocument();
    unmount();
    await shell({ can: (p) => p !== "core.event.read" });
    expect(screen.queryByRole("region", { name: "Recent activity" })).not.toBeInTheDocument();
  });
});

describe("white-labeling", () => {
  it("shows a reseller's logo, name and favicon instead of Racksail's", async () => {
    const icon = document.createElement("link");
    icon.rel = "icon";
    icon.type = "image/svg+xml";
    icon.href = "/favicon.svg";
    document.head.append(icon);
    const reseller = builtinTheme("racksail");
    reseller.id = "acme";
    reseller.name = "Acme";
    reseller.assets = {
      logoLight: "logo.svg",
      logoDark: "logo-dark.svg",
      mark: "mark.svg",
      favicon: "icon.png",
    };
    const { unmount } = await shell({
      theme: {
        layers: { reseller },
        fileURL: (layer, path) => `/api/v1/themes/${layer}/files/${path}`,
        brandName: "Acme Hosting",
      },
    });
    const home = screen.getByRole("link", { name: "Acme Hosting" });
    const images = [...home.querySelectorAll("img")].map((img) => img.getAttribute("src"));
    expect(images).toEqual([
      "/api/v1/themes/reseller/files/mark.svg",
      "/api/v1/themes/reseller/files/logo.svg",
    ]);
    await screen.findByRole("heading", { level: 1, name: "Home" });
    await waitFor(() => expect(document.title).toBe("Home · Acme Hosting"));
    expect(icon.getAttribute("href")).toBe("/api/v1/themes/reseller/files/icon.png");
    expect(icon).not.toHaveAttribute("type");

    unmount();
    expect(icon.getAttribute("href")).toBe("/favicon.svg");
    expect(icon).toHaveAttribute("type", "image/svg+xml");
    icon.remove();
  });

  it("draws Racksail's logo without a theme's, rather than typing the name beside its mark", async () => {
    await shell();
    const home = screen.getByRole("link", { name: "Racksail" });
    expect(home.querySelector("img")).toBeNull();
    // The mark on narrow screens, and the logo, which draws the name, on wide ones.
    expect([...home.querySelectorAll("svg")].map((svg) => svg.getAttribute("viewBox"))).toEqual([
      mark.viewBox,
      horizontalLogo.viewBox,
    ]);
    expect(home.textContent).toBe("");
  });

  it("types a brand's name beside its mark when it has no logo", async () => {
    await shell({ theme: { brandName: "Acme Hosting" } });
    const home = screen.getByRole("link", { name: "Acme Hosting" });
    expect(home).toHaveTextContent("Acme Hosting");
    expect(home.querySelector(`svg[viewBox="${horizontalLogo.viewBox}"]`)).toBeNull();
  });

  it("loads the server's custom CSS while an admin has it on", async () => {
    const custom = () => document.head.querySelector<HTMLLinkElement>("link[data-rs-custom]");
    const { unmount } = await shell({ theme: { customCSSURL: "/api/v1/theme/custom.css" } });
    expect(custom()?.getAttribute("href")).toBe("/api/v1/theme/custom.css");
    expect(custom()?.rel).toBe("stylesheet");
    unmount();
    expect(custom()).toBeNull();
  });
});

describe("a screen that fails", () => {
  /** A module whose screen throws until it's fixed. */
  function failing(error: unknown) {
    const state = { broken: true };
    const module: ModuleUI = {
      ...web,
      routes: [
        {
          path: "/sites",
          title: { id: "web.sites" },
          screen: async () => ({
            default: () => {
              if (state.broken) {
                throw error;
              }
              return <h1>All sites</h1>;
            },
          }),
        },
      ],
    };
    return { module, state };
  }

  it("says what went wrong in the shell, with details, and tries again", async () => {
    const user = userEvent.setup();
    allowConsole(/sites\.map is not a function/, /Error in route match: \/web\/sites/);
    const { module, state } = failing(new TypeError("sites.map is not a function"));
    await shell({ modules: [module], path: "/web/sites" });
    const failure = await screen.findByRole("alert");
    expect(
      within(failure).getByRole("heading", { level: 1, name: "This screen ran into a problem" }),
    ).toBeInTheDocument();
    expect(failure).toHaveTextContent("sites.map is not a function");
    // The rest of the panel still works.
    expect(screen.getByRole("navigation", { name: "Main" })).toBeInTheDocument();
    expect(
      screen.getAllByRole("button", { name: /Search or run a command/ }).length,
    ).toBeGreaterThan(0);

    await user.click(within(failure).getByRole("button", { name: "Details" }));
    const details = within(failure).getByText(/TypeError: sites\.map is not a function/);
    expect(details.textContent).toMatch(/^\/web\/sites\nTypeError: sites\.map is not a function\n/);

    state.broken = false;
    await user.click(within(failure).getByRole("button", { name: "Try again" }));
    expect(await screen.findByRole("heading", { name: "All sites" })).toBeInTheDocument();
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
  });

  it("gives the code and status of a problem from the panel for a bug report", async () => {
    const user = userEvent.setup();
    allowConsole(/The panel answered with status 503/, /Error in route match: \/web\/sites/);
    const { module } = failing(
      new ApiError(503, {
        type: "about:blank",
        status: 503,
        code: "core.unavailable",
        params: { what: "The panel" },
        instance: "/api/v1/web/sites",
      }),
    );
    await shell({ modules: [module], path: "/web/sites" });
    const failure = await screen.findByRole("alert");
    expect(failure).toHaveTextContent(
      "The panel isn't available right now. Try again in a moment.",
    );
    await user.click(within(failure).getByRole("button", { name: "Details" }));
    expect(within(failure).getByText(/core\.unavailable \(503\)/)).toHaveTextContent(
      '/web/sites core.unavailable (503) {"what":"The panel"} /api/v1/web/sites',
    );
  });
});

describe("the top bar on phones", () => {
  it("gives the page's name a row of its own under the buttons", async () => {
    await shell({ path: "/web/sites" });
    await screen.findByRole("heading", { name: "All sites" });
    const bar = screen.getByRole("banner");
    const trail = within(bar).getByRole("navigation", { name: "Where you are" });
    // Layout can't be measured here, so this holds the classes that wrap
    // the trail onto a row as wide as the bar below the phone's breakpoint
    // and keep it between the logo and the buttons above it; the browser
    // suite measures the name itself.
    expect(bar).toHaveClass("flex-wrap", "sm:flex-nowrap");
    expect(trail).toHaveClass("order-last", "basis-full", "sm:order-none", "sm:flex-1");
    expect(within(trail).getByText("Sites")).toHaveAttribute("aria-current", "page");
    expect(within(trail).getByText("Sites")).toHaveClass("truncate");
  });

  it("leaves no empty row on the home screen, which has no trail", async () => {
    await shell();
    await screen.findByRole("heading", { level: 1, name: "Home" });
    expect(screen.getByRole("navigation", { name: "Where you are" })).toHaveClass(
      "hidden",
      "sm:block",
    );
  });
});

describe("the menu on phones", () => {
  it("opens as a sheet and closes when a page is chosen", async () => {
    const user = userEvent.setup();
    await shell();
    const button = screen.getByRole("button", { name: "Open the menu" });
    expect(button).toHaveAttribute("aria-expanded", "false");
    await user.click(button);
    const sheet = await screen.findByRole("dialog", { name: "Racksail" });
    // Its title is the logo, which names it, rather than the name typed.
    expect(within(sheet).getByRole("img", { name: "Racksail" })).toHaveAttribute(
      "viewBox",
      horizontalLogo.viewBox,
    );
    expect(
      within(sheet).queryByText("Racksail", { ignore: "script, style, title" }),
    ).not.toBeInTheDocument();
    await user.click(
      within(within(sheet).getByRole("navigation", { name: "Main" })).getByRole("link", {
        name: "Sites",
      }),
    );
    expect(await screen.findByRole("heading", { name: "All sites" })).toBeInTheDocument();
    await waitFor(() =>
      expect(screen.queryByRole("dialog", { name: "Racksail" })).not.toBeInTheDocument(),
    );
  });
});

describe("appearance settings", () => {
  it("apply to the page at once and stay in the browser", async () => {
    const user = userEvent.setup();
    await shell({ path: "/settings/appearance" });
    expect(
      await screen.findByRole("heading", { level: 1, name: "Appearance" }),
    ).toBeInTheDocument();
    const root = document.documentElement;
    const choose = async (group: string, option: string) =>
      user.click(
        within(screen.getByRole("radiogroup", { name: group })).getByRole("radio", {
          name: option,
        }),
      );

    await choose("Light or dark", "Dark");
    expect(root).toHaveAttribute("data-theme", "dark");
    await choose("Contrast", "High");
    expect(root).toHaveAttribute("data-contrast", "high");
    await choose("Density", "Compact");
    expect(root).toHaveAttribute("data-density", "compact");
    await choose("Text size", "Larger");
    expect(root).toHaveAttribute("data-text-size", "larger");
    await choose("Motion", "Reduce motion");
    expect(root).toHaveAttribute("data-motion", "reduce");
    expect(JSON.parse(window.localStorage.getItem("racksail.preferences") ?? "{}")).toEqual({
      mode: "dark",
      contrast: "high",
      density: "compact",
      textSize: "larger",
      motion: "reduce",
    });

    await choose("Light or dark", "Match the system");
    expect(root).not.toHaveAttribute("data-theme");
  });
});

describe("the shell's accessibility", () => {
  it("has no problems axe can find on the home screen, with the dock open", {
    timeout: axeTimeout(1),
  }, async () => {
    matchMediaQueries(...desktop);
    await shell({ modules: [web, ai] });
    await screen.findByRole("heading", { name: "How can I help?" });
    expect(await axeViolations(document, { page: true })).toEqual([]);
  });

  it("has none in the command bar or the shortcut help", { timeout: axeTimeout(2) }, async () => {
    const user = userEvent.setup();
    await shell();
    await user.keyboard("{Control>}k{/Control}");
    await screen.findByRole("dialog", { name: "Command bar" });
    expect(await axeViolations()).toEqual([]);
    await user.keyboard("{Escape}");
    await user.keyboard("?");
    await screen.findByRole("dialog", { name: "Keyboard shortcuts" });
    expect(await axeViolations()).toEqual([]);
  });

  it("has none on the settings and appearance pages", { timeout: axeTimeout(2) }, async () => {
    const { router } = await shell({ path: "/settings" });
    expect(await screen.findByRole("heading", { level: 1, name: "Settings" })).toBeInTheDocument();
    expect(await axeViolations(document, { page: true })).toEqual([]);
    await router.navigate({ to: "/settings/appearance" });
    expect(
      await screen.findByRole("heading", { level: 1, name: "Appearance" }),
    ).toBeInTheDocument();
    expect(await axeViolations(document, { page: true })).toEqual([]);
  });
});
