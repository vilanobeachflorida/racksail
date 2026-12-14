import { parse } from "@formatjs/icu-messageformat-parser";
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeAll, describe, expect, it, vi } from "vitest";
import type { Kind, Resource } from "@/app/screens/resources/kinds";
import { ApiError } from "@/lib/api/client";
import { shellMessages } from "@/lib/i18n";
import { pseudoMessage } from "@/lib/pseudo";
import { untranslatedText } from "@/test/pseudo";
import { fakeApi, json, renderApp, renderShell, renderWithProviders } from "@/test/render";
import { accountKind, changeSet } from "@/test/resources";
import type { Diff, Entry, KeyInfo, TerminalSession, TerminalTicket } from "./api";
import { loadFilesMessages } from "./i18n";
import files from "./index";
import entryWords from "./messages/en.json";
import errors from "./messages/errors/en.json";
import restWords from "./messages/rest/en.json";
import filesRest from "./rest";
import { DiffView } from "./screens/compare";
import screens from "./screens/messages/en.json";
import { keysFromText, keysToText } from "./screens/sftp-users";
import { ticketTransport } from "./transport";

const messages = { ...shellMessages, ...entryWords, ...restWords };

// xterm.js needs a real canvas and layout, so the terminals here write to
// a stand-in that keeps what they were given.
const written: (string | Uint8Array)[] = [];

vi.mock("@xterm/xterm", () => ({
  Terminal: class {
    options: Record<string, unknown>;
    cols = 80;
    rows = 24;
    constructor(options: Record<string, unknown>) {
      this.options = options;
    }
    loadAddon() {}
    attachCustomKeyEventHandler() {}
    open(parent: HTMLElement) {
      parent.append(document.createElement("textarea"));
    }
    write(data: string | Uint8Array) {
      written.push(data);
    }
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

/** A WebSocket the test opens and reads by hand. */
class FakeWebSocket {
  static CONNECTING = 0;
  static OPEN = 1;
  static sockets: FakeWebSocket[] = [];
  readonly url: string;
  readyState = FakeWebSocket.CONNECTING;
  binaryType = "blob";
  sent: string[] = [];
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
  close() {}
  open() {
    this.readyState = FakeWebSocket.OPEN;
    this.target.dispatchEvent(new Event("open"));
  }
}

// The screens and their words load the first time one shows, as in the
// panel; loading them up front keeps the first test from timing out on a
// busy machine while they are compiled.
beforeAll(async () => {
  await Promise.all([
    import("./screens/browser"),
    import("./screens/editor"),
    import("./screens/compare"),
    import("./screens/terminal"),
    import("./screens/sftp-users"),
    import("./screens/ssh-keys"),
    import("./screens/sessions"),
    loadFilesMessages("en"),
  ]);
}, 60_000);

afterEach(async () => {
  vi.unstubAllGlobals();
  FakeWebSocket.sockets.length = 0;
  written.length = 0;
  // A test's toasts would show in the next test's panel.
  const { toast } = await import("sonner");
  toast.dismiss();
});

function kind(fields: Record<string, unknown> & { name: string }): Kind {
  return {
    module: "files",
    description: "For tests.",
    scope: "account",
    levels: ["account"],
    risks: { create: "low", update: "medium", delete: "medium" },
    actions: [],
    indexes: [],
    events: [],
    backup: { covered: true },
    spec: { type: "object", properties: { name: { type: "string" } } },
    status: { type: "object", properties: { phase: { type: "string" } } },
    inputs: {},
    outputs: {},
    ...fields,
  } as unknown as Kind;
}

const sftpKind = kind({
  name: "files.sftp_user",
  title: "SFTP user",
  plural: "SFTP users",
  prefix: "sftp",
  path: "/api/v1/files/sftp-users",
  ui: { icon: "users-round", titleField: "name" },
});

const shellKind = kind({
  name: "files.shell",
  title: "Shell access",
  plural: "Shell access",
  prefix: "shell",
  path: "/api/v1/files/shells",
  ui: { icon: "square-terminal" },
});

const accountID = "acct_01k00000000000000000000shop";

function account(name: string, slug: string) {
  return {
    id: accountID,
    kind: "core.account",
    scope: { level: "account", id: accountID },
    generation: 1,
    revision: 1,
    createdAt: "2026-10-01T10:00:00Z",
    updatedAt: "2026-10-01T10:00:00Z",
    spec: { name, slug },
    status: { phase: "ready" },
  };
}

function entry(path: string, fields: Partial<Entry> = {}): Entry {
  const name = path.slice(path.lastIndexOf("/") + 1);
  return {
    name,
    path,
    type: "file",
    size: 1536,
    mode: 0o644,
    modTime: "2026-10-20T10:00:00Z",
    owner: "shop",
    group: "shop",
    readable: true,
    writable: true,
    ...fields,
  };
}

function folder(path: string, fields: Partial<Entry> = {}): Entry {
  return entry(path, { type: "folder", size: 4096, mode: 0o755, ...fields });
}

function resource(
  id: string,
  kindName: string,
  spec: Record<string, unknown>,
  status: Record<string, unknown> = {},
): Resource {
  return {
    id,
    kind: kindName,
    scope: { level: "account", id: accountID },
    generation: 1,
    revision: 3,
    createdAt: "2026-10-01T10:00:00Z",
    updatedAt: "2026-10-01T10:00:00Z",
    spec,
    status: { phase: "ready", observedGeneration: 1, ...status },
  } as Resource;
}

const designer = resource(
  "sftp_01k000000000000000designer",
  "files.sftp_user",
  {
    name: "designer",
    directory: "sites/example.com",
    readOnly: true,
    password: "{SHA512-CRYPT}$6$x",
  },
  { login: "shop-designer", signIn: "both" },
);

const shell = resource(
  "shell_01k00000000000000000shell",
  "files.shell",
  { ssh: true, people: ["user_ada"], keys: [] },
  { login: "shop-shell" },
);

const keyList: KeyInfo[] = [
  {
    source: "person",
    owner: "user_ada",
    ownerName: "Ada",
    login: "shop-shell",
    name: "laptop",
    type: "ssh-ed25519",
    fingerprint: "SHA256:adalaptop",
    active: true,
  },
  {
    source: "sftp",
    owner: designer.id,
    ownerName: "designer",
    login: "shop-designer",
    name: "studio",
    type: "ssh-ed25519",
    fingerprint: "SHA256:studio",
    active: false,
  },
];

const sessions: TerminalSession[] = [
  {
    id: "term_1",
    kind: "root",
    actor: "user_ada",
    actorName: "Ada",
    from: "192.0.2.10",
    started: "2026-10-26T09:00:00Z",
    ended: "2026-10-26T09:02:05Z",
    reason: "idle",
    in: 10,
    out: 200,
    logged: true,
  },
  {
    id: "term_2",
    kind: "account",
    account: accountID,
    slug: "shop",
    actor: "user_ada",
    actorName: "Ada",
    started: "2026-10-26T10:00:00Z",
    in: 1,
    out: 2,
  },
  {
    id: "term_3",
    kind: "account",
    account: accountID,
    slug: "blog",
    actor: "user_ada",
    actorName: "Ada",
    started: "2026-10-25T08:00:00Z",
    ended: "2026-10-25T08:30:00Z",
    reason: "interrupted",
    in: 4,
    out: 80,
  },
];

type Route = (request: Request) => Response | Promise<Response>;
type Sent = { method: string; path: string; search: string; body: unknown; headers: Headers };

const base = `/api/v1/files/accounts/${accountID}`;

/** A panel with an account and its files, recording what it is sent. */
function panel(routes: Record<string, Route> = {}) {
  const sent: Sent[] = [];
  const record =
    (route: Route): Route =>
    async (request) => {
      const url = new URL(request.url);
      const text = request.method === "GET" ? "" : await request.clone().text();
      let body: unknown;
      try {
        body = text ? JSON.parse(text) : undefined;
      } catch {
        body = text;
      }
      sent.push({
        method: request.method,
        path: url.pathname,
        search: url.search,
        body,
        headers: request.headers,
      });
      return route(request);
    };
  const all: Record<string, Route> = {
    "GET /api/v1/kinds": () => json({ kinds: [accountKind, sftpKind, shellKind] }),
    "GET /api/v1/core/accounts": () => json({ items: [account("Shop", "shop")] }),
    [`GET ${base}/entries`]: (request) => {
      const path = new URL(request.url).searchParams.get("path") ?? "";
      if (path === "sites") {
        return json({
          path,
          folder: folder("sites"),
          entries: [folder("sites/example.com")],
        });
      }
      return json({
        path: "",
        folder: folder(""),
        entries: [
          folder("sites"),
          folder("logs", { writable: false, owner: "root", mode: 0o755 }),
          entry("index.php"),
          entry("logo.png", { size: 20480 }),
        ],
      });
    },
    [`GET ${base}/trash`]: () =>
      json({
        bytes: 2048,
        items: [
          {
            id: "20261025101500-0a1b2c3d",
            path: "old.php",
            type: "file",
            size: 2048,
            deletedAt: "2026-10-25T10:15:00Z",
            deletedBy: "Ada",
          },
        ],
      }),
    "GET /api/v1/files/sftp-users": () => json({ items: [designer] }),
    "GET /api/v1/files/shells": () => json({ items: [shell] }),
    "GET /api/v1/core/users": () =>
      json({ items: [{ id: "user_ada", spec: { name: "Ada", username: "ada" } }] }),
    [`GET ${base}/ssh-keys`]: () => json({ keys: keyList }),
    "GET /api/v1/files/terminal-sessions": () => json({ sessions }),
    "GET /api/v1/changesets": () => json({ changeSets: [] }),
    ...routes,
  };
  return {
    api: fakeApi(Object.fromEntries(Object.entries(all).map(([k, route]) => [k, record(route)]))),
    sent,
  };
}

function show(path: string, routes: Record<string, Route> = {}, can?: (p: string) => boolean) {
  const p = panel(routes);
  const view = renderShell({
    modules: [files],
    messages,
    path,
    api: p.api,
    states: { files: "on" },
    ...(can ? { can } : {}),
  });
  return { ...p, ...view };
}

describe("the module's catalogs", () => {
  it("are valid messages under the module's id, with no id in two", () => {
    for (const catalog of [entryWords, restWords, screens]) {
      for (const [id, text] of Object.entries(catalog)) {
        expect(id.startsWith("files."), id).toBe(true);
        expect(() => parse(text, { requiresOtherClause: true }), id).not.toThrow();
      }
    }
    for (const [id, text] of Object.entries(errors)) {
      expect(id.startsWith("error.files."), id).toBe(true);
      expect(() => parse(text, { requiresOtherClause: true }), id).not.toThrow();
    }
    const ids = [entryWords, restWords, screens, errors].flatMap((c) => Object.keys(c));
    expect(ids.filter((id, i) => ids.indexOf(id) !== i)).toEqual([]);
  });
});

describe("the file manager", () => {
  it("lists an account's folder as its user sees it, and opens a folder", async () => {
    const user = userEvent.setup();
    const { sent } = show("/files");
    expect(await screen.findByRole("button", { name: "index.php" })).toBeInTheDocument();
    expect(screen.getAllByText("rw-r--r--")).toHaveLength(2);
    // What the account's user can't change says so.
    const logs = screen.getByRole("button", { name: "logs" }).closest("tr") as HTMLElement;
    expect(within(logs).getByText("Read only")).toBeInTheDocument();
    expect(screen.getByText("20 KiB")).toBeInTheDocument();

    await user.click(screen.getByRole("button", { name: "sites" }));
    expect(await screen.findByRole("button", { name: "example.com" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "sites", current: "page" })).toBeInTheDocument();
    expect(
      sent.some(
        (s) =>
          s.path === `${base}/entries` && new URLSearchParams(s.search).get("path") === "sites",
      ),
    ).toBe(true);
  });

  it("makes a folder where it is, once", async () => {
    const user = userEvent.setup();
    const { sent } = show("/files?path=sites", {
      [`POST ${base}/folders`]: () => json(folder("sites/uploads")),
    });
    await user.click(await screen.findByRole("button", { name: "New folder" }));
    const dialog = await screen.findByRole("dialog");
    await user.type(within(dialog).getByRole("textbox", { name: "Name" }), "uploads");
    await user.click(within(dialog).getByRole("button", { name: "Create the folder" }));
    await waitFor(() => expect(sent.some((s) => s.path === `${base}/folders`)).toBe(true));
    const made = sent.find((s) => s.path === `${base}/folders`) as Sent;
    expect(made.body).toEqual({ path: "sites/uploads" });
    expect(made.headers.get("Idempotency-Key")).toBeTruthy();
  });

  it("moves what is chosen to the trash after asking", async () => {
    const user = userEvent.setup();
    const { sent } = show("/files", {
      [`POST ${base}/trash`]: () => json({ items: [] }),
    });
    await user.click(await screen.findByRole("checkbox", { name: "Choose index.php" }));
    expect(screen.getByText("1 item chosen")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Move to the trash" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog).toHaveTextContent("Move index.php to the trash?");
    await user.click(within(dialog).getByRole("button", { name: "Move to the trash" }));
    await waitFor(() =>
      expect(sent.find((s) => s.path === `${base}/trash` && s.method === "POST")?.body).toEqual({
        paths: ["index.php"],
      }),
    );
  });

  it("puts back what the trash holds", async () => {
    const user = userEvent.setup();
    const restoreAt = `${base}/trash/20261025101500-0a1b2c3d/restore`;
    const { sent } = show("/files?view=trash", {
      [`POST ${restoreAt}`]: () => json(entry("old.php")),
    });
    expect(await screen.findByText("old.php")).toBeInTheDocument();
    expect(screen.getByText(/1 item in the trash, 2 KiB in all/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Put back" }));
    await waitFor(() => expect(sent.some((s) => s.path === restoreAt)).toBe(true));
  });

  it("empties the trash after asking, and says what stays in it", async () => {
    const user = userEvent.setup();
    const { sent } = show("/files?view=trash", {
      [`DELETE ${base}/trash`]: () => json({ items: 0, bytes: 0, kept: 1 }),
    });
    await user.click(await screen.findByRole("button", { name: "Empty the trash" }));
    const dialog = await screen.findByRole("alertdialog");
    await user.click(within(dialog).getByRole("button", { name: "Empty the trash" }));
    expect(
      await screen.findByText(
        "One item stays in the trash: it holds what the account's user may not delete.",
      ),
    ).toBeInTheDocument();
    expect(sent.some((s) => s.method === "DELETE" && s.path === `${base}/trash`)).toBe(true);
  });

  it("searches what files hold", async () => {
    const user = userEvent.setup();
    const { sent } = show("/files", {
      [`GET ${base}/search`]: () =>
        json({
          scanned: 12,
          matches: [
            {
              ...entry("sites/example.com/wp-config.php"),
              lines: [{ line: 3, text: "eval(base64_decode($x));" }],
            },
          ],
        }),
    });
    await user.type(await screen.findByRole("searchbox", { name: "Find files" }), "base64_decode");
    await user.click(screen.getByRole("combobox", { name: "Look in" }));
    await user.click(await screen.findByRole("option", { name: "What files hold" }));
    await user.click(screen.getByRole("button", { name: "Find" }));
    expect(await screen.findByText("Line 3: eval(base64_decode($x));")).toBeInTheDocument();
    expect(screen.getByText("1 match")).toBeInTheDocument();
    const asked = sent.find((s) => s.path === `${base}/search`) as Sent;
    expect(new URLSearchParams(asked.search).get("text")).toBe("base64_decode");
    expect(new URLSearchParams(asked.search).get("name")).toBeNull();
  });

  it("uploads a file in pieces and puts it in place", async () => {
    const user = userEvent.setup();
    const upload = `${base}/uploads/up_1`;
    const { sent, container } = show("/files", {
      [`POST ${base}/uploads`]: () =>
        json({
          id: "up_1",
          path: "notes.txt",
          size: 7,
          pieceBytes: 4,
          pieces: 2,
          received: [],
          bytes: 0,
          complete: false,
          createdAt: "2026-10-26T10:00:00Z",
          expiresAt: "2026-10-26T11:00:00Z",
        }),
      [`PUT ${upload}/pieces/0`]: () => json({}),
      [`PUT ${upload}/pieces/1`]: () => json({}),
      [`POST ${upload}/finish`]: () => json(entry("notes.txt", { size: 7 })),
    });
    await screen.findByRole("button", { name: "index.php" });
    const input = container.querySelector('input[type="file"]') as HTMLInputElement;
    await user.upload(input, new File(["abcdefg"], "notes.txt", { type: "text/plain" }));
    await waitFor(() => expect(sent.some((s) => s.path === `${upload}/finish`)).toBe(true));
    expect(sent.find((s) => s.path === `${base}/uploads`)?.body).toEqual({
      path: "notes.txt",
      size: 7,
      replace: false,
    });
    expect(sent.filter((s) => s.method === "PUT").map((s) => [s.path, s.body])).toEqual([
      [`${upload}/pieces/0`, "abcd"],
      [`${upload}/pieces/1`, "efg"],
    ]);
  });

  it("removes an upload whose piece won't go", async () => {
    const user = userEvent.setup();
    const upload = `${base}/uploads/up_2`;
    const { sent, container } = show("/files", {
      [`POST ${base}/uploads`]: () =>
        json({
          id: "up_2",
          path: "notes.txt",
          size: 3,
          pieceBytes: 4,
          pieces: 1,
          received: [],
          bytes: 0,
          complete: false,
          createdAt: "2026-10-26T10:00:00Z",
          expiresAt: "2026-10-26T11:00:00Z",
        }),
      [`PUT ${upload}/pieces/0`]: () =>
        json({ type: "about:blank", status: 503, code: "test.down", detail: "Down" }, 503),
      [`DELETE ${upload}`]: () => json({}),
    });
    await screen.findByRole("button", { name: "index.php" });
    const input = container.querySelector('input[type="file"]') as HTMLInputElement;
    await user.upload(input, new File(["abc"], "notes.txt"));
    await waitFor(() => expect(sent.some((s) => s.method === "DELETE")).toBe(true));
    // The piece was tried three times before giving up.
    expect(sent.filter((s) => s.method === "PUT")).toHaveLength(3);
    expect(sent.some((s) => s.path.endsWith("/finish"))).toBe(false);
  });

  it("say so while the module is off", async () => {
    const p = panel();
    renderShell({
      modules: [files],
      messages,
      path: "/files",
      api: p.api,
      states: { files: "off" },
    });
    expect(await screen.findByText(/is off/)).toBeInTheDocument();
  });

  it("leaves out what changes files for who may only read them", async () => {
    show("/files", {}, (p) => p !== "files.file.write");
    expect(await screen.findByRole("button", { name: "index.php" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Upload" })).toBeNull();
    expect(screen.queryByRole("checkbox", { name: "Choose index.php" })).toBeNull();
  });
});

describe("the editor", () => {
  const text = {
    path: "index.php",
    content: "<?php echo 1;\n",
    sha256: "sha-before",
    size: 14,
    modTime: "2026-10-20T10:00:00Z",
    writable: true,
  };

  async function edit(routes: Record<string, Route>) {
    const p = show("/files/edit?path=index.php", {
      [`GET ${base}/content`]: () => json(text),
      ...routes,
    });
    const box = await screen.findByRole("textbox", { name: "What index.php holds" });
    const { EditorView } = await import("@codemirror/view");
    const view = EditorView.findFromDOM(box);
    if (!view) {
      throw new Error("no editor");
    }
    act(() => view.dispatch({ changes: { from: 0, insert: "// edited\n" } }));
    return p;
  }

  it("saves a file against the version it opened", async () => {
    const user = userEvent.setup();
    const { sent } = await edit({ [`PUT ${base}/content`]: () => json(entry("index.php")) });
    expect(screen.getByText(/Not saved yet/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Save" }));
    await waitFor(() =>
      expect(sent.find((s) => s.method === "PUT")?.body).toEqual({
        path: "index.php",
        content: "// edited\n<?php echo 1;\n",
        expect: "sha-before",
      }),
    );
  });

  it("says when the file changed since it opened, and saves over it only when asked", async () => {
    const user = userEvent.setup();
    let reads = 0;
    let saves = 0;
    const { sent } = await edit({
      [`GET ${base}/content`]: () => {
        reads++;
        return json(
          reads === 1 ? text : { ...text, content: "<?php echo 2;\n", sha256: "sha-theirs" },
        );
      },
      [`PUT ${base}/content`]: () => {
        saves++;
        return saves === 1
          ? json(
              {
                type: "about:blank",
                status: 409,
                code: "files.changed",
                detail: "index.php changed",
              },
              409,
            )
          : json(entry("index.php"));
      },
    });
    await user.click(screen.getByRole("button", { name: "Save" }));
    expect(await screen.findByText("The file changed while you edited it")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Save mine anyway" }));
    await waitFor(() => expect(saves).toBe(2));
    expect(
      sent.filter((s) => s.method === "PUT").map((s) => (s.body as { expect: string }).expect),
    ).toEqual(["sha-before", "sha-theirs"]);
  });

  it("offers a download for a file that doesn't hold text", async () => {
    show("/files/edit?path=logo.png", {
      [`GET ${base}/content`]: () =>
        json({ ...text, path: "logo.png", content: "", binary: true, size: 20480 }),
    });
    expect(await screen.findByText("This file doesn't hold text")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Download" })).toHaveAttribute(
      "href",
      `${base}/download?path=logo.png`,
    );
  });
});

describe("the comparison with a snapshot", () => {
  const diff: Diff = {
    path: "index.php",
    version: "snap-1",
    added: 2,
    removed: 1,
    hunks: [
      {
        oldStart: 1,
        oldLines: 2,
        newStart: 1,
        newLines: 3,
        lines: [
          { kind: "same", text: "<?php" },
          { kind: "removed", text: "echo 1;" },
          { kind: "added", text: "echo 2;" },
          { kind: "added", text: "echo 3;" },
        ],
      },
    ],
  } as Diff;

  it("shows each stretch that changed, with what was added and removed", async () => {
    renderWithProviders(<DiffView diff={diff} />, { messages: { ...messages, ...screens } });
    expect(screen.getByText("2 lines added, 1 removed since the snapshot.")).toBeInTheDocument();
    expect(
      screen.getByText("In the snapshot from line 1, 2 lines; now from line 1, 3 lines"),
    ).toBeInTheDocument();
    expect(screen.getByText("echo 1;").closest("li")).toHaveTextContent("-Removed:echo 1;");
    expect(screen.getByText("echo 3;").closest("li")).toHaveTextContent("+Added:echo 3;");
  });

  it("says when the file is as the snapshot has it", () => {
    renderWithProviders(<DiffView diff={{ ...diff, same: true, hunks: [] }} />, {
      messages: { ...messages, ...screens },
    });
    expect(screen.getByText("The file is as the snapshot has it.")).toBeInTheDocument();
  });
});

describe("the screens before there's an account", () => {
  const none = { "GET /api/v1/core/accounts": () => json({ items: [] }) };

  it("offer opening one with its hosting while hosting is on", async () => {
    renderShell({
      modules: [files],
      messages,
      path: "/files",
      api: panel(none).api,
      states: { files: "on", hosting: "on" },
    });
    expect(await screen.findByText("No accounts yet")).toBeInTheDocument();
    expect(screen.queryByText(/under Hosting/)).not.toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open an account" })).toHaveAttribute(
      "href",
      "/hosting/open",
    );
  });

  it("offer opening one on the accounts' screen while hosting is off", async () => {
    show("/files/terminal", none);
    expect(await screen.findByRole("link", { name: "Open an account" })).toHaveAttribute(
      "href",
      "/accounts?new=1",
    );
  });

  it("offer it only to who may open accounts", async () => {
    show("/files/ssh-keys", none, (p) => p !== "core.account.create");
    expect(await screen.findByText("No accounts yet")).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Open an account" })).not.toBeInTheDocument();
  });
});

describe("SFTP users", () => {
  it("are listed with their folder and how they sign in", async () => {
    show("/files/sftp-users");
    expect(await screen.findByText("shop-designer")).toBeInTheDocument();
    expect(screen.getByText("sites/example.com")).toBeInTheDocument();
    expect(screen.getByText("A password or keys")).toBeInTheDocument();
    expect(screen.getByText("1 SFTP user")).toBeInTheDocument();
  });

  it("say there's no account to have them yet, rather than wait for one", async () => {
    const { sent } = show("/files/sftp-users", {
      "GET /api/v1/core/accounts": () => json({ items: [] }),
    });
    expect(await screen.findByText("No accounts yet")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "New SFTP user" })).not.toBeInTheDocument();
    expect(sent.some((s) => s.path === "/api/v1/files/sftp-users")).toBe(false);
  });

  it("are added through the change preview, with the password as a secret", async () => {
    const user = userEvent.setup();
    const { sent } = show("/files/sftp-users", {
      "POST /api/v1/files/sftp-users": () =>
        json(changeSet({ id: "chg_sftp", title: "Add shop-backup", changes: [] })),
    });
    await user.click(await screen.findByRole("button", { name: "New SFTP user" }));
    const form = await screen.findByRole("dialog");
    // Sent without a name, it says so and goes to it.
    await user.click(within(form).getByRole("button", { name: "Preview the change" }));
    expect(within(form).getByText("One field needs attention.")).toBeInTheDocument();
    expect(within(form).getByRole("textbox", { name: "Name" })).toHaveFocus();
    expect(sent.some((s) => s.method === "POST")).toBe(false);
    await user.type(within(form).getByRole("textbox", { name: "Name" }), "backup");
    expect(within(form).getByText("Signs in as shop-backup.")).toBeInTheDocument();
    await user.type(within(form).getByRole("textbox", { name: "Folder" }), "/backups/");
    await user.type(within(form).getByLabelText("Password"), "correct horse");
    await user.click(within(form).getByRole("button", { name: "Preview the change" }));
    await waitFor(() =>
      expect(
        sent.find((s) => s.path === "/api/v1/files/sftp-users" && s.method === "POST"),
      ).toBeTruthy(),
    );
    const asked = sent.find((s) => s.method === "POST") as Sent;
    expect(asked.search).toBe("?dryRun=true");
    expect(asked.body).toEqual({
      spec: { name: "backup", directory: "backups" },
      scope: { level: "account", id: accountID },
      secrets: { password: "correct horse" },
    });
    expect(await screen.findByText("Add the SFTP user shop-backup")).toBeInTheDocument();
  });

  it("keep their keys' names when the keys are written out and read back", () => {
    const keys = [{ name: "studio", publicKey: "ssh-ed25519 AAAAC3Nza studio@mac" }];
    const text = `${keysToText(keys)}\n\nssh-ed25519 AAAAC3Nzb\n`;
    expect(keysFromText(text, keys)).toEqual([
      { name: "studio", publicKey: "ssh-ed25519 AAAAC3Nza studio@mac" },
      { name: "Key 2", publicKey: "ssh-ed25519 AAAAC3Nzb" },
    ]);
  });
});

describe("SSH keys", () => {
  it("list every key that signs in to the account, with whose it is", async () => {
    show("/files/ssh-keys");
    expect(await screen.findByText("Ada, from their profile")).toBeInTheDocument();
    expect(screen.getByText("designer, an SFTP user")).toBeInTheDocument();
    expect(screen.getByText("Signs in")).toBeInTheDocument();
    expect(screen.getByText("Doesn't sign in now")).toBeInTheDocument();
    expect(screen.getByRole("switch", { name: "Sign in over SSH" })).toBeChecked();
  });

  it("turn on shell access through the change preview", async () => {
    const user = userEvent.setup();
    const { sent } = show("/files/ssh-keys", {
      "GET /api/v1/files/shells": () => json({ items: [] }),
      "POST /api/v1/files/shells": () =>
        json(changeSet({ id: "chg_shell", title: "Turn on shell access", changes: [] })),
    });
    await user.click(await screen.findByRole("button", { name: "Turn on shell access for shop" }));
    await waitFor(() =>
      expect(
        sent.find((s) => s.path === "/api/v1/files/shells" && s.method === "POST")?.body,
      ).toEqual({
        spec: {},
        scope: { level: "account", id: accountID },
      }),
    );
  });
});

describe("the terminal", () => {
  const ticket: TerminalTicket = {
    ticket: "t1",
    url: "/api/v1/files/terminals/t1",
    expires: "2026-10-26T10:01:00Z",
    kind: "account",
  };

  it("opens a shell of the account with a ticket, then its WebSocket", async () => {
    vi.stubGlobal("WebSocket", FakeWebSocket);
    const user = userEvent.setup();
    const { sent } = show("/files/terminal?dir=sites", {
      "POST /api/v1/files/terminals": () => json(ticket),
    });
    expect(
      await screen.findByText(
        "The shell runs in the account's sandbox, as its own user, and opens in sites.",
      ),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Open the terminal" }));
    await waitFor(() => expect(FakeWebSocket.sockets).toHaveLength(1));
    expect(sent.find((s) => s.path === "/api/v1/files/terminals")?.body).toEqual({
      account: accountID,
      dir: "sites",
      cols: 80,
      rows: 24,
    });
    expect(new URL(FakeWebSocket.sockets[0]?.url ?? "").pathname).toBe(ticket.url);
  });

  it("asks to turn on shell access when the account has none", async () => {
    show("/files/terminal", { "GET /api/v1/files/shells": () => json({ items: [] }) });
    expect(await screen.findByText("shop has no shell access")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Turn on shell access" })).toHaveAttribute(
      "href",
      `/files/ssh-keys?account=${accountID}`,
    );
  });

  it("offers the root terminal only to who may open it, and asks for it first", async () => {
    vi.stubGlobal("WebSocket", FakeWebSocket);
    const user = userEvent.setup();
    const { unmount } = show("/files/terminal", {}, (p) => p !== "files.terminal.root");
    expect(await screen.findByRole("button", { name: "Open the terminal" })).toBeInTheDocument();
    expect(screen.queryByRole("tab", { name: "The server" })).toBeNull();
    unmount();

    const { sent } = show("/files/terminal", {
      "POST /api/v1/files/terminals/root": () =>
        json({ ...ticket, ticket: "r1", url: "/api/v1/files/terminals/root/r1", kind: "root" }),
    });
    await user.click(await screen.findByRole("tab", { name: "The server" }));
    await user.click(await screen.findByRole("button", { name: "Open the root terminal" }));
    await waitFor(() => expect(FakeWebSocket.sockets).toHaveLength(1));
    // The ticket asked for when opening is the one the terminal connects with.
    expect(sent.filter((s) => s.path === "/api/v1/files/terminals/root")).toHaveLength(1);
    expect(new URL(FakeWebSocket.sockets[0]?.url ?? "").pathname).toBe(
      "/api/v1/files/terminals/root/r1",
    );
  });
});

describe("a terminal's ticket transport", () => {
  it("sends what was typed before the ticket came once the WebSocket opens", async () => {
    vi.stubGlobal("WebSocket", FakeWebSocket);
    let give: (t: TerminalTicket) => void = () => {};
    const transport = ticketTransport(
      () => new Promise((resolve) => (give = resolve)),
      () => "",
      "https://panel.example.com/files/terminal",
    );
    transport.resize(100, 30);
    transport.send("ls\r");
    give({ ticket: "t", url: "/api/v1/files/terminals/t", expires: "", kind: "account" });
    await waitFor(() => expect(FakeWebSocket.sockets).toHaveLength(1));
    const socket = FakeWebSocket.sockets[0] as FakeWebSocket;
    expect(socket.url).toBe("wss://panel.example.com/api/v1/files/terminals/t");
    socket.open();
    expect(socket.sent).toEqual([
      '{"type":"resize","cols":100,"rows":30}',
      '{"type":"input","data":"ls\\r"}',
    ]);
  });

  it("closes with what went wrong when no ticket comes", async () => {
    const ended: string[] = [];
    const transport = ticketTransport(
      () =>
        Promise.reject(
          new ApiError(403, {
            type: "about:blank",
            status: 403,
            code: "files.no_shell",
            title: "Forbidden",
            detail: "no shell",
          }),
        ),
      (error) => (error instanceof ApiError ? error.code : "?"),
    );
    transport.onClose((reason) => ended.push(reason));
    await waitFor(() => expect(ended).toEqual(["files.no_shell"]));
  });

  it("opens nothing when closed before its ticket comes", async () => {
    vi.stubGlobal("WebSocket", FakeWebSocket);
    let give: (t: TerminalTicket) => void = () => {};
    const transport = ticketTransport(
      () => new Promise((resolve) => (give = resolve)),
      () => "",
    );
    transport.close();
    give({ ticket: "t", url: "/t", expires: "", kind: "account" });
    await Promise.resolve();
    await Promise.resolve();
    expect(FakeWebSocket.sockets).toHaveLength(0);
  });
});

describe("the terminal log", () => {
  it("lists who opened which terminal, for how long and why it ended", async () => {
    show("/files/sessions");
    expect(await screen.findByText("Root")).toBeInTheDocument();
    expect(screen.getByText("Shell of shop")).toBeInTheDocument();
    expect(screen.getByText("2 minutes 5 seconds")).toBeInTheDocument();
    expect(screen.getByText("Idle for too long")).toBeInTheDocument();
    expect(screen.getByText("Still open")).toBeInTheDocument();
    expect(screen.getByText("Cut off when the panel restarted")).toBeInTheDocument();
  });

  it("plays back what a root terminal showed", async () => {
    const user = userEvent.setup();
    const shown = "root@shop:~# ls\r\n";
    const { sent } = show("/files/sessions", {
      "GET /api/v1/files/terminal-sessions/term_1/transcript": () =>
        json({ session: sessions[0], data: btoa(shown) }),
    });
    await user.click(await screen.findByRole("button", { name: "Play back" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("Root terminal of Ada");
    await waitFor(() => expect(written.length).toBeGreaterThan(0));
    expect(new TextDecoder().decode(written.at(-1) as Uint8Array)).toBe(shown);
    expect(sent.some((s) => s.path.endsWith("/term_1/transcript"))).toBe(true);
  });
});

describe("what the module adds to other screens", () => {
  it("is a card of shortcuts on the home screen", async () => {
    show("/");
    const browse = await screen.findByRole("link", { name: "Browse files" });
    expect(browse).toHaveAttribute("href", "/files");
    const card = browse.closest("ul") as HTMLElement;
    expect(within(card).getByRole("link", { name: "SFTP users" })).toHaveAttribute(
      "href",
      "/files/sftp-users",
    );
  });

  it("opens a site's folder from the command bar", () => {
    const browse = filesRest.resourceCommands?.find((c) => c.id === "browse");
    const navigate = vi.fn();
    const site = resource("site_1", "web.site", { name: "example.com" });
    void browse?.run({ navigate, kind: "web.site", resource: site });
    expect(navigate).toHaveBeenCalledWith(
      `/files?account=${accountID}&path=${encodeURIComponent("sites/example.com")}`,
    );
  });

  it("gives accounts tabs of their files, keys and terminal log, and sites one of their folder", () => {
    const tabs = filesRest.tabs ?? [];
    expect(tabs.filter((t) => t.kinds.includes("core.account")).map((t) => t.id)).toEqual([
      "files",
      "keys",
      "terminals",
    ]);
    expect(tabs.filter((t) => t.kinds.includes("web.site")).map((t) => t.id)).toEqual([
      "site-files",
    ]);
  });

  it("opens a site's tab in the site's folder", async () => {
    const { default: SiteFilesTab } = await import("./tabs/site-files");
    const { api, sent } = panel({
      [`GET ${base}/entries`]: () =>
        json({
          path: "sites/example",
          folder: folder("sites/example"),
          entries: [entry("sites/example/index.html")],
        }),
    });
    const site = resource("site_1", "web.site", { name: "example" });
    // A tab shows inside a screen of the panel, under its router.
    const root = createRootRoute({
      component: () => <SiteFilesTab kind="web.site" resource={site} />,
    });
    const router = createRouter({
      routeTree: root,
      history: createMemoryHistory({ initialEntries: ["/web/sites/site_1"] }),
    });
    renderWithProviders(<RouterProvider router={router} />, { api, messages });
    expect(await screen.findByRole("button", { name: "index.html" })).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "example", current: "page" })).toBeInTheDocument();
    expect(
      sent.some(
        (s) =>
          s.path === `${base}/entries` &&
          new URLSearchParams(s.search).get("path") === "sites/example",
      ),
    ).toBe(true);
  });
});

describe("under a pseudo-locale", () => {
  it("leaves nothing on the module's screens outside the catalogs", {
    timeout: 60_000,
  }, async () => {
    const x = (text: string) => pseudoMessage(text, "en-XA");
    // Greek data, and permissions of none, keep what the panel shows apart
    // from what the catalogs say.
    const greek = (path: string, fields: Partial<Entry> = {}) =>
      entry(path, { mode: 0, owner: "κατάστημα", group: "κατάστημα", ...fields });
    const greekUser = resource(
      designer.id,
      "files.sftp_user",
      { name: "σχεδιαστής", directory: "ιστότοποι", readOnly: true },
      { login: "κατάστημα-σχεδιαστής", signIn: "keys" },
    );
    const { api } = panel({
      "GET /api/v1/core/accounts": () => json({ items: [account("Κατάστημα", "κατάστημα")] }),
      [`GET ${base}/entries`]: () =>
        json({
          path: "",
          folder: greek("", { type: "folder" }),
          entries: [greek("ιστότοποι", { type: "folder" }), greek("σημειώσεις")],
        }),
      "GET /api/v1/files/sftp-users": () => json({ items: [greekUser] }),
      [`GET ${base}/ssh-keys`]: () =>
        json({
          keys: [
            {
              ...keyList[0],
              ownerName: "Άντα",
              login: "κατάστημα-κέλυφος",
              name: "φορητός",
              type: "κλειδί",
              fingerprint: "ΣΗΑ256",
            },
          ],
        }),
      "GET /api/v1/core/users": () =>
        json({ items: [{ id: "user_ada", spec: { name: "Άντα", username: "άντα" } }] }),
      "GET /api/v1/files/shells": () =>
        json({ items: [{ ...shell, status: { phase: "ready", login: "κατάστημα-κέλυφος" } }] }),
      "GET /api/v1/files/terminal-sessions": () =>
        json({
          sessions: sessions.map((s) => ({ ...s, actorName: "Άντα", slug: "κατάστημα" })),
        }),
    });
    for (const [path, shown] of [
      ["/files", "σημειώσεις"],
      ["/files/sftp-users", "κατάστημα-σχεδιαστής"],
      ["/files/ssh-keys", "φορητός"],
      ["/files/terminal", x("Open the terminal")],
      ["/files/sessions", x("Root")],
    ] as const) {
      const { unmount } = renderApp(api, path, { locale: "en-XA" });
      // The first time, the whole app loads in the pseudo-locale, its
      // catalogs made from the English ones, which can take seconds on a
      // busy machine.
      await screen.findByRole("heading", { level: 1 }, { timeout: 15_000 });
      expect((await screen.findAllByText(shown)).length).toBeGreaterThan(0);
      expect(untranslatedText(), path).toEqual([]);
      unmount();
    }
  });
});
