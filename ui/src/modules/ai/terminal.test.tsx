import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from "vitest";
import type { Kind } from "@/app/screens/resources/kinds";
import { dockQuery } from "@/app/shell-state";
import { endKeptTerminals } from "@/design/components/terminal";
import type { PanelSession } from "@/lib/api/session";
import { shellMessages } from "@/lib/i18n";
import { fakeApi, fakeLive, json, renderShell } from "@/test/render";
import { changeSet } from "@/test/resources";
import type { OwnTerminal, Status } from "./api";
import { askAssistant } from "./ask";
import ai from "./index";
import catalog from "./messages/en.json";
import { showTerminal } from "./show-terminal";

const messages = { ...shellMessages, ...catalog };

// xterm.js needs a real canvas and layout; what the terminal shows is the
// design system's to test.
vi.mock("@xterm/xterm", () => ({
  Terminal: class {
    options: Record<string, unknown>;
    cols = 100;
    rows = 40;
    modes = { applicationCursorKeysMode: false };
    parser = { registerOscHandler: () => {} };
    constructor(options: Record<string, unknown>) {
      this.options = options;
    }
    loadAddon() {}
    attachCustomKeyEventHandler() {}
    open(parent: HTMLElement) {
      parent.append(document.createElement("textarea"));
    }
    focus() {}
    write() {}
    onData() {
      return { dispose: () => {} };
    }
    dispose() {}
  },
}));
vi.mock("@xterm/addon-fit", () => ({
  FitAddon: class {
    fit() {}
  },
}));
vi.mock("@xterm/addon-web-links", () => ({ WebLinksAddon: class {} }));

/** A WebSocket the test opens and ends by hand. */
class FakeWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static sockets: FakeWebSocket[] = [];
  readonly url: string;
  readyState = FakeWebSocket.CONNECTING;
  binaryType = "blob";
  closed = false;
  private target = new EventTarget();

  constructor(url: URL | string) {
    this.url = String(url);
    FakeWebSocket.sockets.push(this);
  }
  addEventListener(type: string, listener: EventListener) {
    this.target.addEventListener(type, listener);
  }
  send() {}
  close() {
    this.closed = true;
  }
  open() {
    this.readyState = FakeWebSocket.OPEN;
    act(() => void this.target.dispatchEvent(new Event("open")));
  }
  end(reason: string) {
    const event = Object.assign(new Event("close"), { reason });
    act(() => void this.target.dispatchEvent(event));
  }
}

const realMatchMedia = window.matchMedia;

beforeAll(async () => {
  await Promise.all([import("./terminal"), import("./panel")]);
}, 60_000);

beforeEach(() => {
  // The dock shows beside the content, as on a wide screen.
  const wide = ["(min-width: 48rem)", dockQuery];
  window.matchMedia = (query: string) =>
    ({ ...realMatchMedia(query), matches: wide.includes(query) }) as MediaQueryList;
  sessionStorage.clear();
  localStorage.clear();
  vi.stubGlobal("WebSocket", FakeWebSocket);
});
afterEach(() => {
  act(() => endKeptTerminals());
  window.matchMedia = realMatchMedia;
  FakeWebSocket.sockets.length = 0;
  vi.unstubAllGlobals();
});

const terminalKind = {
  name: "ai.terminal",
  module: "ai",
  title: "Assistant terminal",
  plural: "terminals",
  description: "For tests.",
  prefix: "aiterm",
  scope: "server",
  path: "/api/v1/ai/terminals",
  risks: { create: "medium", update: "medium", delete: "medium" },
  actions: [],
  indexes: [],
  events: [],
  ui: { titleField: "program" },
  spec: { type: "object", properties: {} },
  status: { type: "object", properties: {} },
  inputs: {},
  outputs: {},
} as unknown as Kind;

const me: PanelSession = {
  user: { id: "usr_me", name: "Sam", home: { level: "server" } },
  permissions: ["*"],
  modules: { ai: "on" },
};

const own: OwnTerminal = {
  id: "aiterm_1",
  program: "claude-code",
  title: "Claude Code",
  ready: true,
};

const model = {
  ref: "openai/gpt-4o-mini",
  provider: "openai",
  model: "gpt-4o-mini",
  default: true,
};

/** The assistant's status, with a model to answer the chat unless it says otherwise. */
function status(extra: Partial<Status> = {}): Status {
  return {
    models: [model],
    mode: "ask",
    configured: true,
    usedTokens: 0,
    memoryMB: 16384,
    recommended: "medium",
    retentionDays: 90,
    ...extra,
  };
}

function resource(id: string, user: string, state: Record<string, unknown>) {
  return {
    id,
    kind: "ai.terminal",
    scope: { level: "server" },
    generation: 1,
    revision: 3,
    createdAt: "2026-12-29T06:00:00Z",
    updatedAt: "2026-12-29T06:00:00Z",
    spec: { user, program: "claude-code", acceptTerms: true },
    status: state,
  };
}

type Route = (request: Request) => Response | Promise<Response>;

function api(extra: Record<string, Route> = {}) {
  return fakeApi({
    "GET /api/v1/kinds": () => json({ kinds: [terminalKind] }),
    "GET /api/v1/health": () => json({ status: "ok", checks: [] }),
    "GET /api/v1/jobs": () => json({ jobs: [] }),
    "GET /api/v1/events": () => json({ events: [] }),
    "GET /api/v1/ai/status": () => json(status()),
    "GET /api/v1/ai/conversations": () => json({ items: [] }),
    "GET /api/v1/ai/terminals": () => json({ items: [] }),
    ...extra,
  });
}

/** Tickets to terminals, and what was asked for each. */
function tickets() {
  const asked: unknown[] = [];
  const route: Route = async (request) => {
    asked.push(await request.json());
    const ticket = `t${asked.length}`;
    return json({
      ticket,
      url: `/api/v1/ai/terminal-sessions/${ticket}`,
      expires: "2026-12-29T06:01:00Z",
    });
  };
  return { asked, routes: { "POST /api/v1/ai/terminal-sessions": route } };
}

const socket = async (n: number) => {
  await waitFor(() => expect(FakeWebSocket.sockets).toHaveLength(n));
  return FakeWebSocket.sockets[n - 1] as FakeWebSocket;
};

const dock = () => screen.findByRole("complementary", { name: "Assistant" });

describe("the assistant terminal's page", () => {
  it("sets the program up once its vendor's terms are accepted", async () => {
    const user = userEvent.setup();
    const sent: { query: string; body: unknown }[] = [];
    renderShell({
      modules: [ai],
      messages,
      path: "/ai/terminal",
      session: me,
      api: api({
        "POST /api/v1/ai/terminals": async (request) => {
          sent.push({ query: new URL(request.url).search, body: await request.json() });
          return json(changeSet({ title: "Create assistant terminal", changes: [] }));
        },
      }),
    });
    expect(
      await screen.findByRole("heading", { level: 1, name: "Assistant terminal" }),
    ).toBeInTheDocument();
    const setUp = screen.getByRole("button", { name: "Set it up" });
    expect(setUp).toBeDisabled();
    expect(screen.getByRole("link", { name: "Consumer Terms" })).toHaveAttribute(
      "href",
      "https://www.anthropic.com/legal/consumer-terms",
    );
    expect(screen.getByRole("link", { name: "Commercial Terms" })).toHaveAttribute(
      "href",
      "https://www.anthropic.com/legal/commercial-terms",
    );
    await user.click(
      screen.getByRole("checkbox", { name: "I accept Anthropic's terms for Claude Code" }),
    );
    await user.click(setUp);
    expect(await screen.findByRole("dialog", { name: "Set up Claude Code" })).toBeInTheDocument();
    expect(sent).toEqual([
      {
        query: "?dryRun=true",
        body: { spec: { acceptTerms: true }, scope: { level: "server" } },
      },
    ]);
  });

  it("shows how the person's own is, and opens it in the dock", async () => {
    const user = userEvent.setup();
    const { routes } = tickets();
    renderShell({
      modules: [ai],
      messages,
      path: "/ai/terminal",
      session: me,
      api: api({
        ...routes,
        "GET /api/v1/ai/status": () => json(status({ terminal: own })),
        "GET /api/v1/ai/terminals": () =>
          json({
            items: [
              resource("aiterm_2", "usr_other", { phase: "ready", version: "2.1.352-1" }),
              resource("aiterm_1", "usr_me", { phase: "ready", version: "2.1.352-1" }),
            ],
          }),
      }),
    });
    expect(await screen.findByText("Version 2.1.352-1")).toBeInTheDocument();
    expect(screen.getByText("Ready")).toBeInTheDocument();
    expect(
      screen.getByRole("link", { name: "One other person's assistant terminal" }),
    ).toHaveAttribute("href", "/ai/terminals");
    const panel = await dock();
    expect(within(panel).getByRole("button", { name: "Chat" })).toHaveAttribute(
      "aria-pressed",
      "true",
    );
    await user.click(screen.getByRole("button", { name: "Open it" }));
    expect(await within(panel).findByRole("button", { name: "Start" })).toBeInTheDocument();
  });

  it("says why it couldn't be set up", async () => {
    renderShell({
      modules: [ai],
      messages,
      path: "/ai/terminal",
      session: me,
      api: api({
        "GET /api/v1/ai/status": () =>
          json(status({ terminal: { ...own, ready: false, failed: true } })),
        "GET /api/v1/ai/terminals": () =>
          json({
            items: [
              resource("aiterm_1", "usr_me", { phase: "failed", message: "The mirror is down." }),
            ],
          }),
      }),
    });
    expect(await screen.findByText("Couldn't be set up")).toBeInTheDocument();
    expect(screen.getByText("The mirror is down.")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Open it" })).toBeDisabled();
  });

  it("leaves it to its person while someone views the panel as them", async () => {
    renderShell({
      modules: [ai],
      messages,
      path: "/ai/terminal",
      session: {
        ...me,
        impersonation: {
          by: "usr_admin",
          name: "Admin",
          startedAt: "2026-12-29T06:00:00Z",
          endsAt: "2026-12-29T07:00:00Z",
        },
      },
      api: api(),
    });
    expect(
      await screen.findByText(/^You are viewing the panel as someone else/),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Set it up" })).not.toBeInTheDocument();
  });

  it("is offered beside the chat's providers and models, to who may open one", async () => {
    const lacking = () => json(status({ models: [], configured: false }));
    const { unmount } = renderShell({
      modules: [ai],
      messages,
      path: "/ai",
      session: me,
      api: api({ "GET /api/v1/ai/status": lacking }),
    });
    const name = "Use Claude Code with your subscription";
    const main = await screen.findByRole("main");
    expect(await within(main).findByRole("link", { name })).toHaveAttribute("href", "/ai/terminal");
    expect(await within(await dock()).findByRole("link", { name })).toBeInTheDocument();
    unmount();
    renderShell({
      modules: [ai],
      messages,
      path: "/ai",
      session: me,
      can: (permission) => permission !== "ai.terminal.open",
      api: api({ "GET /api/v1/ai/status": lacking }),
    });
    expect((await screen.findAllByText("No model yet")).length).toBeGreaterThan(0);
    expect(screen.queryByRole("link", { name })).not.toBeInTheDocument();
  });
});

describe("the dock's assistant terminal", () => {
  it("can be started once the server has set it up", async () => {
    const { live, sources } = fakeLive();
    let terminal: OwnTerminal = { ...own, ready: false };
    renderShell({
      modules: [ai],
      messages,
      live,
      session: me,
      api: api({
        "GET /api/v1/ai/status": () => json(status({ models: [], configured: false, terminal })),
      }),
    });
    // Without a model for the chat, the dock starts at the terminal.
    const panel = await dock();
    expect(await within(panel).findByText("Setting up Claude Code")).toBeInTheDocument();
    terminal = own;
    const stream = await waitFor(() => {
      const found = sources.find((s) => s.url === "/api/v1/resources/stream");
      expect(found).toBeDefined();
      return found;
    });
    act(() => {
      stream?.open();
      stream?.emit("notice", { op: "status", id: own.id, kind: "ai.terminal" });
    });
    expect(await within(panel).findByRole("button", { name: "Start" })).toBeInTheDocument();
  });

  it("goes on while the dock is closed or shows the chat, until its person ends it", async () => {
    const user = userEvent.setup();
    const { asked, routes } = tickets();
    renderShell({
      modules: [ai],
      messages,
      session: me,
      api: api({ ...routes, "GET /api/v1/ai/status": () => json(status({ terminal: own })) }),
    });
    let panel = await dock();
    const composer = await within(panel).findByRole("textbox", {
      name: "Message to the assistant",
    });
    await user.type(composer, "half a question");
    await user.click(within(panel).getByRole("button", { name: "Claude Code" }));
    await user.click(await within(panel).findByRole("button", { name: "Start" }));
    const first = await socket(1);
    expect(asked).toEqual([{ start: "new", cols: 80, rows: 24 }]);
    expect(new URL(first.url).pathname).toBe("/api/v1/ai/terminal-sessions/t1");
    first.open();
    expect(await within(panel).findByText("Connected")).toBeInTheDocument();

    await user.click(within(panel).getByRole("button", { name: "Chat" }));
    expect(within(panel).getByRole("textbox", { name: "Message to the assistant" })).toHaveValue(
      "half a question",
    );
    expect(within(panel).queryByText("Connected")).not.toBeInTheDocument();
    await user.click(within(panel).getByRole("button", { name: "Claude Code" }));
    expect(await within(panel).findByText("Connected")).toBeInTheDocument();

    await user.click(within(panel).getByRole("button", { name: "Close the assistant" }));
    await user.click(await screen.findByRole("button", { name: "Open the assistant" }));
    panel = await dock();
    expect(await within(panel).findByText("Connected")).toBeInTheDocument();
    expect(FakeWebSocket.sockets).toHaveLength(1);
    expect(first.closed).toBe(false);

    first.end("The program ended.");
    expect(within(panel).getByText("Disconnected: The program ended.")).toBeInTheDocument();
    await user.click(within(panel).getByRole("button", { name: "Reconnect" }));
    const second = await socket(2);
    expect(asked[1]).toEqual({ start: "continue", cols: 80, rows: 24 });
    second.open();
    await user.click(within(panel).getByRole("button", { name: "End" }));
    expect(second.closed).toBe(true);
    await user.click(
      await within(panel).findByRole("button", { name: "Go on where you left off" }),
    );
    await socket(3);
    expect(asked[2]).toEqual({ start: "continue", cols: 80, rows: 24 });
  });

  it("makes way for questions to the assistant, and shows when a screen opens it", async () => {
    renderShell({
      modules: [ai],
      messages,
      session: me,
      api: api({
        "GET /api/v1/ai/status": () =>
          json(status({ models: [], configured: false, terminal: own })),
      }),
    });
    const panel = await dock();
    expect(await within(panel).findByRole("button", { name: "Start" })).toBeInTheDocument();
    // The module's overlay takes the question once it has loaded.
    await waitFor(() => {
      act(() => askAssistant("/help"));
      expect(within(panel).getByRole("button", { name: "Chat" })).toHaveAttribute(
        "aria-pressed",
        "true",
      );
    });
    expect(within(panel).queryByRole("button", { name: "Start" })).not.toBeInTheDocument();
    act(() => showTerminal());
    expect(await within(panel).findByRole("button", { name: "Start" })).toBeInTheDocument();
  });
});
