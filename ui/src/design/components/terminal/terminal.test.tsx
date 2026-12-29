import { act, screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it, vi } from "vitest";
import { renderWithProviders } from "@/test/render";
import { Terminal } from ".";
import { copiedText } from "./clipboard";
import { endKeptTerminal, endKeptTerminals, keptTerminal } from "./kept";
import { type TerminalTransport, ticketTransport, webSocketTransport } from "./transport";

// xterm.js needs a real canvas and layout, so the tests swap in a stand-in
// that records what the component does with it.
const terminals: FakeXTerm[] = [];

/** How many lines have room, with the letters the browser has now. */
let room = 24;

class FakeXTerm {
  options: Record<string, unknown>;
  cols = 80;
  rows = 24;
  /** The lines that have room by the letters it measured last. */
  fitting = room;
  textarea: HTMLTextAreaElement | undefined;
  written: (string | Uint8Array)[] = [];
  disposed = false;
  focused = false;
  keyHandler: ((event: KeyboardEvent) => boolean) | undefined;
  /** What the terminal does with escape sequences the component handles, by their numbers. */
  sequences = new Map<number, (data: string) => boolean>();
  parser = {
    registerOscHandler: (code: number, handler: (data: string) => boolean) => {
      this.sequences.set(code, handler);
    },
  };
  private listeners = new Set<(data: string) => void>();

  constructor(options: Record<string, unknown>) {
    // It measures its letters again when it is given another font.
    this.options = new Proxy(options, {
      set: (target, name, value) => {
        if (name === "fontFamily" && target.fontFamily !== value) {
          this.fitting = room;
        }
        return Reflect.set(target, name, value);
      },
    });
    terminals.push(this);
  }
  loadAddon(addon: { terminal?: FakeXTerm }) {
    addon.terminal = this;
  }
  attachCustomKeyEventHandler(handler: (event: KeyboardEvent) => boolean) {
    this.keyHandler = handler;
  }
  /** Whether xterm.js would take a key press, rather than leave it to the browser. */
  takes(key: string, init: KeyboardEventInit = {}) {
    return this.keyHandler?.(new KeyboardEvent("keydown", { key, ...init })) ?? true;
  }
  open(parent: HTMLElement) {
    this.textarea = document.createElement("textarea");
    parent.append(this.textarea);
  }
  focus() {
    this.focused = true;
  }
  modes = { applicationCursorKeysMode: false };
  input(data: string) {
    this.type(data);
  }
  paste(text: string) {
    this.type(text);
  }
  write(data: string | Uint8Array) {
    this.written.push(data);
  }
  onData(listener: (data: string) => void) {
    this.listeners.add(listener);
    return { dispose: () => this.listeners.delete(listener) };
  }
  /** Someone types in the terminal. */
  type(data: string) {
    this.textarea?.dispatchEvent(new KeyboardEvent("keydown", { bubbles: true }));
    this.answer(data);
  }
  /** The terminal says something to its program by itself. */
  answer(data: string) {
    for (const listener of this.listeners) {
      listener(data);
    }
  }
  dispose() {
    this.disposed = true;
  }
}

vi.mock("@xterm/xterm", () => ({ Terminal: FakeXTerm }));
vi.mock("@xterm/addon-fit", () => ({
  FitAddon: class {
    terminal?: FakeXTerm;
    fit() {
      if (this.terminal) {
        this.terminal.rows = this.terminal.fitting;
      }
    }
  },
}));
vi.mock("@xterm/addon-web-links", () => ({ WebLinksAddon: class {} }));

function fakeTransport() {
  const listeners = {
    data: new Set<(data: string | Uint8Array) => void>(),
    open: new Set<() => void>(),
    close: new Set<(reason: string) => void>(),
  };
  const on =
    <T,>(set: Set<T>) =>
    (listener: T) => {
      set.add(listener);
      return () => {
        set.delete(listener);
      };
    };
  const transport = {
    send: vi.fn(),
    answer: vi.fn(),
    resize: vi.fn(),
    close: vi.fn(),
    onData: on(listeners.data),
    onOpen: on(listeners.open),
    onClose: on(listeners.close),
  } satisfies TerminalTransport;
  const emit = <T extends unknown[]>(set: Set<(...args: T) => void>, ...args: T) =>
    act(() => {
      for (const listener of set) {
        listener(...args);
      }
    });
  return {
    transport,
    open: () => emit(listeners.open),
    output: (data: string) => emit(listeners.data, data),
    end: (reason: string) => emit(listeners.close, reason),
  };
}

afterEach(() => {
  terminals.length = 0;
  room = 24;
  Reflect.deleteProperty(document, "fonts");
  document.documentElement.style.removeProperty("--rs-font-mono");
  vi.unstubAllGlobals();
});

describe("the terminal", () => {
  it("connects, shows output, sends input and fits the window", async () => {
    const session = fakeTransport();
    const { unmount } = renderWithProviders(
      <Terminal label="Shell on web1" connect={() => session.transport} />,
    );
    expect(await screen.findByText("Connecting")).toBeInTheDocument();
    const xterm = terminals[0] as FakeXTerm;
    expect(xterm.textarea).toHaveAccessibleName("Shell on web1");
    expect(xterm.options.fontSize).toBe(13);

    session.open();
    expect(screen.getByText("Connected")).toBeInTheDocument();
    expect(session.transport.resize).toHaveBeenCalledWith(80, 24);
    session.output("racksail@web1:~$ ");
    expect(xterm.written).toEqual(["racksail@web1:~$ "]);
    xterm.type("ls\r");
    expect(session.transport.send).toHaveBeenCalledWith("ls\r");

    unmount();
    expect(session.transport.close).toHaveBeenCalled();
    expect(xterm.disposed).toBe(true);
  });

  it("counts its lines again once its font has come", async () => {
    let come = () => {};
    const load = vi.fn(() => new Promise<void>((resolve) => (come = resolve)));
    Object.defineProperty(document, "fonts", { configurable: true, value: { load } });
    document.documentElement.style.setProperty("--rs-font-mono", "Plex");
    room = 35;
    const session = fakeTransport();
    renderWithProviders(<Terminal label="Shell" connect={() => session.transport} />);
    await screen.findByText("Connecting");
    session.open();
    expect(session.transport.resize).toHaveBeenLastCalledWith(80, 35);
    expect(load).toHaveBeenCalledWith("13px Plex");
    // Its letters are taller than those of the font that stood in for it.
    room = 31;
    await act(async () => come());
    expect(session.transport.resize).toHaveBeenLastCalledWith(80, 31);
    expect((terminals[0] as FakeXTerm).options.fontFamily).toBe("Plex");
  });

  it("keeps the lines it counted when its font can't be had", async () => {
    const load = vi.fn(() => Promise.reject(new Error("offline")));
    Object.defineProperty(document, "fonts", { configurable: true, value: { load } });
    const session = fakeTransport();
    renderWithProviders(<Terminal label="Shell" connect={() => session.transport} />);
    await screen.findByText("Connecting");
    session.open();
    expect(load).toHaveBeenCalled();
    expect(session.transport.resize).toHaveBeenLastCalledWith(80, 24);
  });

  it("keeps Tab for the shell, except after Esc, which lets keyboard users leave", async () => {
    const session = fakeTransport();
    renderWithProviders(<Terminal label="Shell" connect={() => session.transport} />);
    await screen.findByText("Connecting");
    const xterm = terminals[0] as FakeXTerm;
    expect(xterm.textarea).toHaveAccessibleDescription(
      "Press Esc, then Tab, to move out of the terminal.",
    );
    expect(xterm.takes("Tab")).toBe(true);
    expect(xterm.takes("Escape")).toBe(true);
    expect(xterm.takes("Tab", { shiftKey: true })).toBe(false);
    expect(xterm.takes("Tab")).toBe(true);
    xterm.takes("Escape");
    xterm.takes("a");
    expect(xterm.takes("Tab")).toBe(true);
  });

  it("says why the session ended and reconnects", async () => {
    const first = fakeTransport();
    const second = fakeTransport();
    const connect = vi
      .fn()
      .mockReturnValueOnce(first.transport)
      .mockReturnValueOnce(second.transport);
    renderWithProviders(<Terminal label="Shell" connect={connect} />);
    await screen.findByText("Connecting");
    first.open();
    first.end("the server restarted");
    expect(screen.getByText("Disconnected: the server restarted")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Reconnect" }));
    expect(connect).toHaveBeenCalledTimes(2);
    expect(first.transport.close).toHaveBeenCalled();
    expect(screen.getByText("Connecting")).toBeInTheDocument();
    second.open();
    expect(screen.getByText("Connected")).toBeInTheDocument();
  });
});

/** A program's escape sequence that copies a text. */
const copying = (text: string) =>
  `c;${btoa(String.fromCharCode(...new TextEncoder().encode(text)))}`;

describe("a kept terminal", () => {
  afterEach(() => endKeptTerminals());

  it("goes on while no screen shows it, and is there with the next one", async () => {
    const session = fakeTransport();
    const connect = vi.fn(() => session.transport);
    const one = renderWithProviders(<Terminal label="Assistant" keep="own" connect={connect} />);
    await screen.findByText("Connecting");
    session.open();
    one.unmount();
    const xterm = terminals[0] as FakeXTerm;
    expect(session.transport.close).not.toHaveBeenCalled();
    expect(xterm.disposed).toBe(false);
    session.output("still working");
    expect(xterm.written).toEqual(["still working"]);

    const two = renderWithProviders(<Terminal label="Assistant" keep="own" connect={connect} />);
    expect(await screen.findByText("Connected")).toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: "Assistant" })).toHaveAccessibleDescription(
      "Press Esc, then Tab, to move out of the terminal.",
    );
    expect(connect).toHaveBeenCalledTimes(1);
    expect(terminals).toHaveLength(1);
    two.unmount();

    endKeptTerminal("own");
    expect(session.transport.close).toHaveBeenCalledTimes(1);
    expect(xterm.disposed).toBe(true);
    expect(keptTerminal("own")).toBeUndefined();
  });

  it("starts anew once it ended and its person reconnects", async () => {
    const first = fakeTransport();
    const second = fakeTransport();
    const connect = vi.fn((before: number) => (before === 0 ? first : second).transport);
    renderWithProviders(<Terminal label="Assistant" keep="own" connect={connect} />);
    await screen.findByText("Connecting");
    first.open();
    first.end("The program ended.");
    await userEvent.click(screen.getByRole("button", { name: "Reconnect" }));
    expect(connect).toHaveBeenLastCalledWith(1);
    expect(first.transport.close).toHaveBeenCalledTimes(1);
    second.open();
    expect(screen.getByText("Connected")).toBeInTheDocument();
    expect(keptTerminal("own")).toBeDefined();
  });

  it("ends with its button, and is closed with it once it ended", async () => {
    const first = fakeTransport();
    const ended = vi.fn();
    const { unmount } = renderWithProviders(
      <Terminal label="Assistant" keep="own" onEnd={ended} connect={() => first.transport} />,
    );
    await screen.findByText("Connecting");
    first.open();
    await userEvent.click(screen.getByRole("button", { name: "End" }));
    expect(first.transport.close).toHaveBeenCalledTimes(1);
    expect(ended).toHaveBeenCalledTimes(1);
    expect(keptTerminal("own")).toBeUndefined();
    unmount();

    const second = fakeTransport();
    renderWithProviders(
      <Terminal label="Assistant" keep="own" onEnd={ended} connect={() => second.transport} />,
    );
    await screen.findByText("Connecting");
    second.end("The program ended.");
    expect(screen.getByRole("button", { name: "Reconnect" })).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Close" }));
    expect(ended).toHaveBeenCalledTimes(2);
  });

  it("ends with everyone else's when its person signs out", async () => {
    const session = fakeTransport();
    const { unmount } = renderWithProviders(
      <Terminal label="Assistant" keep="own" connect={() => session.transport} />,
    );
    await screen.findByText("Connecting");
    unmount();
    endKeptTerminals();
    expect(session.transport.close).toHaveBeenCalled();
    expect((terminals[0] as FakeXTerm).disposed).toBe(true);
  });
});

describe("a terminal on a touch screen", () => {
  const real = window.matchMedia;
  afterEach(() => {
    window.matchMedia = real;
  });

  it("has the keys its keyboard lacks, and pasting", async () => {
    window.matchMedia = (query: string) =>
      ({ ...real(query), matches: query === "(pointer: coarse)" }) as MediaQueryList;
    const user = userEvent.setup();
    const session = fakeTransport();
    renderWithProviders(<Terminal label="Shell" connect={() => session.transport} />);
    await screen.findByText("Connecting");
    expect(screen.queryByRole("toolbar", { name: "Keys" })).not.toBeInTheDocument();
    session.open();
    const sent = () => session.transport.send.mock.calls.map(([data]) => data);
    for (const name of ["Esc", "Tab", "Ctrl+C", "Up", "Left"]) {
      await user.click(screen.getByRole("button", { name }));
    }
    expect(sent()).toEqual(["\x1b", "\t", "\x03", "\x1b[A", "\x1b[D"]);
    (terminals[0] as FakeXTerm).modes.applicationCursorKeysMode = true;
    await user.click(screen.getByRole("button", { name: "Down" }));
    expect(sent().at(-1)).toBe("\x1bOB");
    await navigator.clipboard.writeText("a code");
    await user.click(screen.getByRole("button", { name: "Paste" }));
    await waitFor(() => expect(sent().at(-1)).toBe("a code"));
  });
});

describe("a terminal's program", () => {
  it("gets answers from the terminal that don't pass for typing", async () => {
    const session = fakeTransport();
    renderWithProviders(<Terminal label="Shell" connect={() => session.transport} />);
    await screen.findByText("Connecting");
    const xterm = terminals[0] as FakeXTerm;
    xterm.answer("\x1b[1;1R");
    expect(session.transport.answer).toHaveBeenLastCalledWith("\x1b[1;1R");
    expect(session.transport.send).not.toHaveBeenCalled();
    xterm.type("l");
    expect(session.transport.send).toHaveBeenLastCalledWith("l");
    // What the program asks once its person stopped typing.
    const later = Date.now() + 2000;
    const clock = vi.spyOn(Date, "now").mockReturnValue(later);
    xterm.answer("\x1b[1;2R");
    clock.mockRestore();
    expect(session.transport.answer).toHaveBeenLastCalledWith("\x1b[1;2R");
    expect(session.transport.send).toHaveBeenCalledTimes(1);
  });

  it("hears a person who only turns the wheel", async () => {
    const session = fakeTransport();
    renderWithProviders(<Terminal label="Shell" connect={() => session.transport} />);
    await screen.findByText("Connecting");
    const xterm = terminals[0] as FakeXTerm;
    xterm.textarea?.dispatchEvent(new WheelEvent("wheel", { bubbles: true, deltaY: 40 }));
    xterm.answer("\x1b[<65;1;1M");
    expect(session.transport.send).toHaveBeenLastCalledWith("\x1b[<65;1;1M");
    expect(session.transport.answer).not.toHaveBeenCalled();
  });

  const link = "https://login.example.com/authorize?state=1";

  it("shows where a link goes before it opens", async () => {
    const user = userEvent.setup();
    const session = fakeTransport();
    renderWithProviders(<Terminal label="Assistant" connect={() => session.transport} />);
    await screen.findByText("Connecting");
    const xterm = terminals[0] as FakeXTerm;
    const handler = xterm.options.linkHandler as { activate: (e: MouseEvent, uri: string) => void };
    act(() => handler.activate(new MouseEvent("click"), link));
    expect(screen.getByText("This link goes to login.example.com.")).toHaveAttribute("title", link);
    const open = screen.getByRole("link", { name: "Open" });
    expect(open).toHaveAttribute("href", link);
    expect(open).toHaveAttribute("rel", "noreferrer noopener");
    await user.click(screen.getByRole("button", { name: "Copy its address" }));
    expect(await navigator.clipboard.readText()).toBe(link);
    expect(screen.queryByRole("link", { name: "Open" })).not.toBeInTheDocument();
    act(() => handler.activate(new MouseEvent("click"), link));
    await user.click(screen.getByRole("button", { name: "Dismiss" }));
    expect(screen.queryByText(/This link goes to/)).not.toBeInTheDocument();
  });

  it("copies while its person is at it, and asks otherwise", async () => {
    const user = userEvent.setup();
    const session = fakeTransport();
    renderWithProviders(<Terminal label="Assistant" copies connect={() => session.transport} />);
    await screen.findByText("Connecting");
    const xterm = terminals[0] as FakeXTerm;
    const copy = xterm.sequences.get(52) as (data: string) => boolean;
    act(() => void copy(copying("out of nowhere")));
    expect(screen.getByText("The program has something for you to copy.")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Copy" }));
    expect(await navigator.clipboard.readText()).toBe("out of nowhere");

    await user.type(xterm.textarea as HTMLTextAreaElement, "c");
    act(() => void copy(copying("grüße")));
    expect(await screen.findByText("Copied")).toBeInTheDocument();
    expect(await navigator.clipboard.readText()).toBe("grüße");
    expect(screen.queryByText(/has something for you/)).not.toBeInTheDocument();
  });

  it("copies nothing where it may not", async () => {
    const session = fakeTransport();
    renderWithProviders(<Terminal label="Shell" connect={() => session.transport} />);
    await screen.findByText("Connecting");
    expect((terminals[0] as FakeXTerm).sequences.size).toBe(0);
    expect(copiedText("c;?")).toBeNull();
    expect(copiedText("c;")).toBeNull();
    expect(copiedText("c;not base64!")).toBeNull();
    expect(copiedText("c;/w==")).toBeNull();
    expect(copiedText(copying("a line"))).toBe("a line");
  });

  it("takes Shift and Enter as a new line where it takes several", async () => {
    const session = fakeTransport();
    renderWithProviders(
      <Terminal label="Assistant" shiftEnter={"\n"} focus connect={() => session.transport} />,
    );
    await screen.findByText("Connecting");
    const xterm = terminals[0] as FakeXTerm;
    expect(xterm.focused).toBe(true);
    expect(xterm.takes("Enter")).toBe(true);
    expect(session.transport.send).not.toHaveBeenCalled();
    expect(xterm.takes("Enter", { shiftKey: true })).toBe(false);
    expect(session.transport.send).toHaveBeenCalledWith("\n");
  });
});

class FakeWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static sockets: FakeWebSocket[] = [];
  readonly url: string;
  readyState = FakeWebSocket.CONNECTING;
  binaryType = "blob";
  sent: string[] = [];
  closedWith: number | undefined;
  private target = new EventTarget();

  constructor(url: URL | string) {
    this.url = String(url);
    FakeWebSocket.sockets.push(this);
  }
  addEventListener(type: string, listener: EventListener) {
    this.target.addEventListener(type, listener);
  }
  send(data: string) {
    this.sent.push(data);
  }
  close(code: number) {
    this.closedWith = code;
  }
  open() {
    this.readyState = FakeWebSocket.OPEN;
    this.target.dispatchEvent(new Event("open"));
  }
  receive(data: string | ArrayBuffer) {
    this.target.dispatchEvent(new MessageEvent("message", { data }));
  }
  end(reason: string) {
    const event = new Event("close") as Event & { reason: string };
    Object.defineProperty(event, "reason", { value: reason });
    this.target.dispatchEvent(event);
  }
}

describe("the WebSocket transport", () => {
  it("connects to the panel's address over ws or wss", () => {
    vi.stubGlobal("WebSocket", FakeWebSocket);
    webSocketTransport("/api/v1/terminal/sessions/t1", "https://panel.example.com/files");
    webSocketTransport("/api/v1/terminal/sessions/t2", "http://192.0.2.10:7205/");
    expect(FakeWebSocket.sockets.map((s) => s.url)).toEqual([
      "wss://panel.example.com/api/v1/terminal/sessions/t1",
      "ws://192.0.2.10:7205/api/v1/terminal/sessions/t2",
    ]);
    expect(FakeWebSocket.sockets[0]?.binaryType).toBe("arraybuffer");
  });

  it("queues input until the connection opens and passes output on", () => {
    vi.stubGlobal("WebSocket", FakeWebSocket);
    FakeWebSocket.sockets.length = 0;
    const transport = webSocketTransport("/t", "https://panel.example.com/");
    const socket = FakeWebSocket.sockets[0] as FakeWebSocket;
    const opened = vi.fn();
    const output: (string | Uint8Array)[] = [];
    const ended: string[] = [];
    transport.onOpen(opened);
    transport.onData((d) => output.push(d));
    transport.onClose((r) => ended.push(r));

    transport.send("ls\r");
    transport.resize(120, 32);
    expect(socket.sent).toEqual([]);
    socket.open();
    expect(opened).toHaveBeenCalled();
    expect(socket.sent).toEqual([
      '{"type":"input","data":"ls\\r"}',
      '{"type":"resize","cols":120,"rows":32}',
    ]);
    transport.send("\u0003");
    expect(socket.sent.at(-1)).toBe('{"type":"input","data":"\\u0003"}');
    transport.answer("\x1b[1;1R");
    expect(socket.sent.at(-1)).toBe('{"type":"answer","data":"\\u001b[1;1R"}');

    socket.receive("hello\r\n");
    socket.receive(new Uint8Array([0x1b, 0x5b, 0x48]).buffer);
    expect(output[0]).toBe("hello\r\n");
    expect(output[1]).toEqual(new Uint8Array([0x1b, 0x5b, 0x48]));

    socket.end("idle for 30 minutes");
    expect(ended).toEqual(["idle for 30 minutes"]);
    transport.close();
    expect(socket.closedWith).toBe(1000);
  });
});

describe("a terminal's ticket transport", () => {
  it("sends what was typed before the ticket came once the WebSocket opens", async () => {
    vi.stubGlobal("WebSocket", FakeWebSocket);
    FakeWebSocket.sockets.length = 0;
    let give: (t: { url: string }) => void = () => {};
    const transport = ticketTransport(
      () => new Promise((resolve) => (give = resolve)),
      () => "",
      "https://panel.example.com/files/terminal",
    );
    transport.resize(100, 30);
    transport.answer("\x1b[1;1R");
    transport.send("ls\r");
    give({ url: "/api/v1/files/terminals/t" });
    await waitFor(() => expect(FakeWebSocket.sockets).toHaveLength(1));
    const socket = FakeWebSocket.sockets[0] as FakeWebSocket;
    expect(socket.url).toBe("wss://panel.example.com/api/v1/files/terminals/t");
    socket.open();
    expect(socket.sent).toEqual([
      '{"type":"resize","cols":100,"rows":30}',
      '{"type":"answer","data":"\\u001b[1;1R"}',
      '{"type":"input","data":"ls\\r"}',
    ]);
  });

  it("closes with what went wrong when no ticket comes", async () => {
    const ended: string[] = [];
    const transport = ticketTransport(
      () => Promise.reject(new Error("no shell")),
      (error) => (error instanceof Error ? error.message : "?"),
    );
    transport.onClose((reason) => ended.push(reason));
    await waitFor(() => expect(ended).toEqual(["no shell"]));
  });

  it("opens nothing when closed before its ticket comes", async () => {
    vi.stubGlobal("WebSocket", FakeWebSocket);
    FakeWebSocket.sockets.length = 0;
    let give: (t: { url: string }) => void = () => {};
    const transport = ticketTransport(
      () => new Promise((resolve) => (give = resolve)),
      () => "",
    );
    transport.close();
    give({ url: "/t" });
    await Promise.resolve();
    await Promise.resolve();
    expect(FakeWebSocket.sockets).toHaveLength(0);
  });
});
