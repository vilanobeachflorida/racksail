import { EditorView } from "@codemirror/view";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Kind, Resource } from "@/app/screens/resources/kinds";
import type { PanelSession } from "@/lib/api/session";
import { shellMessages } from "@/lib/i18n";
import { LiveClient } from "@/lib/live";
import { axeTimeout, axeViolations } from "@/test/axe";
import {
  FakeEventSource,
  fakeApi,
  fakeLive,
  json,
  renderShell,
  renderWithProviders,
} from "@/test/render";
import { accountKind, changeSet } from "@/test/resources";
import ConsoleTab from "./console-tab";
import { ContainersScreen } from "./i18n";
import containers from "./index";
import LogsTab from "./logs-tab";
import catalog from "./messages/en.json";
import catalogRest from "./messages/rest/en.json";
import containersRest from "./rest";
import UpdatesTab from "./updates-tab";
import UsageTab from "./usage-tab";

// xterm.js needs a real canvas, so the console's terminal gets a stand-in.
vi.mock("@xterm/xterm", () => ({
  Terminal: class {
    cols = 80;
    rows = 24;
    textarea: HTMLTextAreaElement | undefined;
    options = {};
    loadAddon() {}
    attachCustomKeyEventHandler() {}
    open(parent: HTMLElement) {
      this.textarea = document.createElement("textarea");
      parent.append(this.textarea);
    }
    write() {}
    onData() {
      return { dispose() {} };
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

const messages = { ...shellMessages, ...catalog, ...catalogRest };

const action = (name: string, title: string, extra: Record<string, unknown> = {}) => ({
  name,
  title,
  summary: title,
  description: `${title} it.`,
  risk: "medium",
  ...extra,
});

function containersKind(name: string, title: string, plural: string, prefix: string): Kind {
  return {
    name,
    module: "containers",
    title,
    plural,
    prefix,
    description: `${title}s for tests.`,
    scope: "account",
    levels: ["server"],
    path: `/api/v1/containers/${plural}`,
    risks: { create: "low", update: "medium", delete: "high" },
    actions: [
      action("start", "Start", { risk: "low" }),
      action("stop", "Stop"),
      action("apply_update", "Update", { long: true }),
      action("roll_back", "Roll back", { hasInput: true }),
    ],
    indexes: [],
    events: [],
    backup: { covered: true },
    ui: { icon: "box", titleField: "name", subtitleField: "image", columns: [] },
    spec: {
      type: "object",
      properties: { name: { type: "string" }, image: { type: "string" } },
    },
    status: { type: "object", properties: { phase: { type: "string" } } },
    inputs: {
      roll_back: { type: "object", properties: { restoreData: { type: "boolean" } } },
    },
    outputs: {},
  } as unknown as Kind;
}

const appKind = containersKind("containers.app", "App", "apps", "app");
const stackKind = containersKind("containers.stack", "Compose stack", "stacks", "stack");
const networkKind = {
  ...containersKind("containers.network", "Container network", "networks", "cnet"),
  scope: "server",
  actions: [],
} as Kind;
const engineKind = {
  ...containersKind("containers.engine", "Container engine", "engines", "cengine"),
  scope: "server",
  actions: [action("prune", "Remove unused images", { risk: "low" })],
} as Kind;

const digest = (c: string) => `sha256:${c.repeat(64)}`;

function app(overrides: Partial<Resource> = {}): Resource {
  return {
    id: "app_01jq0000000000000000000001",
    kind: "containers.app",
    scope: { level: "server" },
    generation: 1,
    revision: 3,
    createdAt: "2026-10-01T10:00:00Z",
    updatedAt: "2026-10-14T09:30:00Z",
    labels: {},
    spec: {
      name: "jellyfin",
      image: "jellyfin/jellyfin:10.10",
      description: "Films for the family",
      web: { port: 8096, publish: true, access: "panel" },
    },
    status: {
      phase: "ready",
      observedGeneration: 1,
      engine: "docker",
      container: { name: "jellyfin", state: "running", health: "healthy" },
      image: { digest: digest("a"), previous: [digest("b")] },
      update: { available: true, latest: digest("c") },
      web: { url: "https://media.example.com" },
    },
    ...overrides,
  } as Resource;
}

const stack = {
  id: "stack_01jq0000000000000000000001",
  kind: "containers.stack",
  scope: { level: "account", id: "acct_01jq0000000000000000000001" },
  generation: 1,
  revision: 2,
  createdAt: "2026-10-02T10:00:00Z",
  updatedAt: "2026-10-02T10:00:00Z",
  labels: {},
  spec: { name: "nextcloud", compose: "services:\n  app:\n    image: nextcloud\n" },
  status: {
    phase: "ready",
    services: [
      { name: "app", container: { name: "nextcloud-app", state: "running" } },
      { name: "db", container: { name: "nextcloud-db", state: "exited" } },
    ],
  },
} as unknown as Resource;

type Route = (request: Request) => Response | Promise<Response>;

/** A panel with the module's kinds and the given resources, recording what it's sent. */
function panel(routes: Record<string, Route> = {}) {
  const sent: { method: string; path: string; search: string; body: unknown }[] = [];
  const all: Record<string, Route> = {
    "GET /api/v1/kinds": () => json({ kinds: [appKind, stackKind, networkKind, engineKind] }),
    "GET /api/v1/containers/apps": () => json({ items: [app()] }),
    "GET /api/v1/containers/stacks": () => json({ items: [stack] }),
    "GET /api/v1/containers/networks": () => json({ items: [] }),
    "GET /api/v1/containers/engines": () => json({ items: [] }),
    "GET /api/v1/containers/apps/app_01jq0000000000000000000001": () => json(app()),
    "GET /api/v1/containers/stacks/stack_01jq0000000000000000000001": () => json(stack),
    "GET /api/v1/containers/publishing": () => json({ available: true, panelAccess: true }),
    "GET /api/v1/jobs": () => json({ jobs: [] }),
    "GET /api/v1/changesets": () => json({ changeSets: [] }),
    "GET /api/v1/events": () => json({ events: [] }),
    ...routes,
  };
  const api = fakeApi(
    Object.fromEntries(
      Object.entries(all).map(([key, route]) => [
        key,
        async (request: Request) => {
          const url = new URL(request.url);
          const text = request.method === "GET" ? "" : await request.clone().text();
          sent.push({
            method: request.method,
            path: url.pathname,
            search: url.search,
            body: text ? JSON.parse(text) : undefined,
          });
          return route(request);
        },
      ]),
    ),
  );
  return { api, sent };
}

function render(path: string, api = panel().api, session: PanelSession | null = null) {
  return renderShell({ modules: [containers], messages, path, api, session });
}

/** The accounts the person can see, as the panel lists them. */
const accounts = () =>
  json({
    items: [
      {
        id: "acct_01jq0000000000000000000001",
        kind: "core.account",
        scope: { level: "account", id: "acct_01jq0000000000000000000001" },
        revision: 1,
        generation: 1,
        createdAt: "2026-10-01T10:00:00Z",
        spec: { name: "Acme", slug: "acme" },
        status: { phase: "ready" },
      },
    ],
  });

/** What was sent to a path, by method. */
const bodies = (sent: ReturnType<typeof panel>["sent"], method: string, path: string) =>
  sent.filter((s) => s.method === method && s.path === path);

const preview = (id: string, kind = "containers.app") =>
  json(
    changeSet({
      id,
      title: "Install",
      changes: [
        {
          op: "create",
          kind,
          id: "app_01jq0000000000000000000009",
          scope: { level: "server" },
          source: { type: "request" },
          after: { name: "jellyfin" },
        },
      ] as never,
    }),
  );

describe("the apps screen", () => {
  it("lists apps and stacks with their state, updates and web interfaces", {
    timeout: axeTimeout(1),
  }, async () => {
    render("/containers", panel({ "GET /api/v1/core/accounts": accounts }).api);
    expect(
      await screen.findByRole("heading", { level: 1, name: "Containers" }),
    ).toBeInTheDocument();
    const apps = await screen.findByRole("table", { name: "Apps" });
    expect(within(apps).getByRole("link", { name: "jellyfin" })).toHaveAttribute(
      "href",
      "/containers/apps/app_01jq0000000000000000000001",
    );
    expect(within(apps).getByText("Running")).toBeInTheDocument();
    expect(within(apps).getByText("Healthy")).toBeInTheDocument();
    expect(within(apps).getByText("Update available")).toBeInTheDocument();
    expect(within(apps).getByRole("link", { name: /media\.example\.com/ })).toHaveAttribute(
      "href",
      "https://media.example.com",
    );
    expect(within(apps).getByText("This server")).toBeInTheDocument();
    const stacks = await screen.findByRole("table", { name: "Compose stacks" });
    expect(within(stacks).getByText("1 of 2 running")).toBeInTheDocument();
    expect(await within(stacks).findByText("Account Acme (acme)")).toBeInTheDocument();
    expect(screen.getAllByRole("link", { name: "Install an app" })[0]).toHaveAttribute(
      "href",
      "/containers/install",
    );
    expect(screen.getByRole("link", { name: "Engine and images" })).toHaveAttribute(
      "href",
      "/settings/containers/engine",
    );
    expect(await axeViolations(document.body)).toEqual([]);
  });

  it("names an account the person can't list by their own accounts, or else by its ID", async () => {
    const who: PanelSession = {
      user: { id: "user_ada", name: "Ada", username: "ada", home: { level: "server" } },
      permissions: ["*"],
      modules: {},
      accounts: [{ id: "acct_01jq0000000000000000000001", name: "Acme", slug: "acme" }],
    };
    const view = render("/containers", panel().api, who);
    const stacks = await screen.findByRole("table", { name: "Compose stacks" });
    expect(await within(stacks).findByText("Account Acme (acme)")).toBeInTheDocument();
    view.unmount();
    render("/containers/stacks/stack_01jq0000000000000000000001");
    expect(await screen.findByText("Account acct_01jq0000000000000000000001")).toBeInTheDocument();
  });

  it("says how to start when there is nothing yet", async () => {
    render(
      "/containers",
      panel({
        "GET /api/v1/containers/apps": () => json({ items: [] }),
        "GET /api/v1/containers/stacks": () => json({ items: [] }),
      }).api,
    );
    expect(await screen.findByText("No apps yet")).toBeInTheDocument();
    expect(screen.getByText("No compose stacks yet")).toBeInTheDocument();
    expect(screen.getAllByRole("link", { name: "Add a compose stack" })).toHaveLength(2);
  });

  it("says it is the stacks that couldn't be loaded when only they fail", async () => {
    render(
      "/containers",
      panel({
        "GET /api/v1/containers/stacks": () =>
          json({ type: "about:blank", status: 500, code: "core.internal", detail: "Down." }, 500),
      }).api,
    );
    expect(await screen.findByText("The compose stacks couldn't be loaded")).toBeInTheDocument();
    expect(screen.queryByText("The apps couldn't be loaded")).toBeNull();
    expect(await screen.findByRole("table", { name: "Apps" })).toBeInTheDocument();
  });
});

describe("installing an app from an image", () => {
  it("names it after its image and previews the change", { timeout: axeTimeout(1) }, async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "POST /api/v1/containers/apps": () => preview("chg_install"),
    });
    render("/containers/install", api);
    expect(
      await screen.findByRole("heading", { level: 1, name: "Install an app" }),
    ).toBeInTheDocument();
    await user.type(screen.getByRole("textbox", { name: /^Image/ }), "jellyfin/jellyfin:10.10");
    expect(screen.getByRole("textbox", { name: /^Name/ })).toHaveValue("jellyfin");
    await user.click(screen.getByRole("button", { name: "Add a port" }));
    await user.type(screen.getByRole("textbox", { name: "On the server, row 1" }), "8096");
    await user.type(screen.getByRole("textbox", { name: "In the container, row 1" }), "8096");
    await user.click(screen.getByRole("checkbox", { name: "Open in the firewall" }));
    await user.click(screen.getByRole("button", { name: "Add a volume" }));
    await user.type(screen.getByRole("textbox", { name: "Name or directory, row 1" }), "config");
    await user.type(
      screen.getByRole("textbox", { name: "Path in the container, row 1" }),
      "/config",
    );
    await user.type(screen.getByRole("textbox", { name: /^Environment variables/ }), "TZ=UTC");
    await user.click(screen.getByRole("switch", { name: "It has a web interface" }));
    await user.type(screen.getByRole("textbox", { name: "Its port in the container" }), "8096");
    expect(await axeViolations(document.body)).toEqual([]);
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(await screen.findByRole("dialog", { name: "Install jellyfin" })).toBeInTheDocument();
    const [request] = bodies(sent, "POST", "/api/v1/containers/apps");
    expect(request?.search).toBe("?dryRun=true");
    expect(request?.body).toEqual({
      spec: {
        name: "jellyfin",
        image: "jellyfin/jellyfin:10.10",
        ports: [{ host: 8096, container: 8096, protocol: "tcp", open: true }],
        volumes: [{ type: "data", name: "config", path: "/config" }],
        env: { TZ: "UTC" },
        network: { mode: "bridge" },
        updates: { policy: "notify" },
        web: { port: 8096, publish: true, access: "panel" },
      },
      scope: { level: "server" },
    });
  });

  const sharesPanel = () => {
    const shareKind = {
      ...containersKind("shares.share", "Share", "shares", "share"),
      module: "shares",
      path: "/api/v1/shares/shares",
      actions: [],
      ui: { icon: "folder", titleField: "name", columns: [] },
    } as Kind;
    const share = (id: string, name: string, scope: { level: string; id?: string }) => ({
      id,
      kind: "shares.share",
      scope,
      generation: 1,
      revision: 1,
      createdAt: "2026-10-01T10:00:00Z",
      updatedAt: "2026-10-01T10:00:00Z",
      labels: {},
      spec: { name },
    });
    return panel({
      "GET /api/v1/kinds": () =>
        json({ kinds: [appKind, stackKind, networkKind, engineKind, shareKind] }),
      "GET /api/v1/shares/shares": () =>
        json({
          items: [
            share("share_01jq0000000000000000000001", "media", { level: "server" }),
            share("share_01jq0000000000000000000002", "notes", {
              level: "account",
              id: "acct_01jq0000000000000000000001",
            }),
          ],
        }),
      "POST /api/v1/containers/apps": () => preview("chg_install"),
    });
  };

  it("mounts a file share while the module that keeps them is on", async () => {
    const user = userEvent.setup();
    const { api, sent } = sharesPanel();
    render("/containers/install", api);
    await user.type(
      await screen.findByRole("textbox", { name: /^Image/ }),
      "jellyfin/jellyfin:10.10",
    );
    await user.click(screen.getByRole("button", { name: "Add a volume" }));
    await user.click(screen.getByRole("combobox", { name: "Type, row 1" }));
    await user.click(await screen.findByRole("option", { name: "File share" }));
    await user.type(
      screen.getByRole("textbox", { name: "Path in the container, row 1" }),
      "/media",
    );
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(bodies(sent, "POST", "/api/v1/containers/apps")).toEqual([]);
    await user.click(screen.getByRole("combobox", { name: "File share, row 1" }));
    // The server's apps mount the server's shares, never an account's.
    expect(screen.queryByRole("option", { name: "notes" })).not.toBeInTheDocument();
    await user.click(await screen.findByRole("option", { name: "media" }));
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    await waitFor(() => expect(bodies(sent, "POST", "/api/v1/containers/apps")).toHaveLength(1));
    expect(bodies(sent, "POST", "/api/v1/containers/apps")[0]?.body).toMatchObject({
      spec: {
        volumes: [{ type: "share", share: "share_01jq0000000000000000000001", path: "/media" }],
      },
    });
  });

  it("offers an account's apps no file shares, which its user can't reach", async () => {
    const user = userEvent.setup();
    const { api } = sharesPanel();
    render("/containers/install?owner=acct_01jq0000000000000000000001", api);
    await user.type(await screen.findByRole("textbox", { name: /^Image/ }), "nginx:1.27");
    await user.click(screen.getByRole("button", { name: "Add a volume" }));
    await user.click(screen.getByRole("combobox", { name: "Type, row 1" }));
    expect(await screen.findByRole("option", { name: "App data" })).toBeInTheDocument();
    expect(screen.queryByRole("option", { name: "File share" })).not.toBeInTheDocument();
  });

  it("limits it and checks its health as More settings say", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "POST /api/v1/containers/apps": () => preview("chg_install"),
    });
    render("/containers/install", api);
    await user.type(await screen.findByRole("textbox", { name: /^Image/ }), "nginx:1.27");
    await user.click(screen.getByRole("button", { name: "More settings" }));
    await user.type(screen.getByRole("textbox", { name: /^CPU limit/ }), "1.5");
    await user.type(screen.getByRole("textbox", { name: /^Memory limit/ }), "512");
    await user.click(screen.getByRole("combobox", { name: "Health check" }));
    await user.click(await screen.findByRole("option", { name: "A shell line" }));
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(screen.getByText("Give the line that checks the app.")).toBeInTheDocument();
    expect(bodies(sent, "POST", "/api/v1/containers/apps")).toEqual([]);
    await user.type(screen.getByRole("textbox", { name: /^Check/ }), "curl -f http://localhost/");
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    await waitFor(() => expect(bodies(sent, "POST", "/api/v1/containers/apps")).toHaveLength(1));
    expect(bodies(sent, "POST", "/api/v1/containers/apps")[0]?.body).toMatchObject({
      spec: {
        name: "nginx",
        resources: { cpus: 1.5, memoryMB: 512 },
        healthCheck: { shell: "curl -f http://localhost/" },
      },
    });
  });

  it("signs in to a private registry, its password sent as a secret", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "POST /api/v1/containers/apps": () => preview("chg_install"),
    });
    render("/containers/install", api);
    await user.type(await screen.findByRole("textbox", { name: /^Image/ }), "ghcr.io/acme/app:1");
    await user.click(screen.getByRole("button", { name: "More settings" }));
    await user.type(screen.getByRole("textbox", { name: /^Registry/ }), "ghcr.io");
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(screen.getByText("Say who signs in to the registry.")).toBeInTheDocument();
    expect(bodies(sent, "POST", "/api/v1/containers/apps")).toEqual([]);
    await user.type(screen.getByRole("textbox", { name: /^Username/ }), "acme");
    await user.type(screen.getByLabelText(/^Password or token/), "ghp_token");
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    await waitFor(() => expect(bodies(sent, "POST", "/api/v1/containers/apps")).toHaveLength(1));
    const body = bodies(sent, "POST", "/api/v1/containers/apps")[0]?.body as {
      spec: { registry?: unknown };
      secrets?: Record<string, string>;
    };
    expect(body.spec.registry).toEqual({ server: "ghcr.io", username: "acme" });
    expect(body.secrets).toEqual({ "registry.password": "ghp_token" });
  });

  it("holds an account's ports to the accounts' range, and opens them on its addresses", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "POST /api/v1/containers/apps": () => preview("chg_install"),
    });
    render("/containers/install?owner=acct_01jq0000000000000000000001", api);
    await user.type(await screen.findByRole("textbox", { name: /^Image/ }), "nginx:1.27");
    expect(
      screen.getByText(
        "An account's apps publish ports on the server from 57000 to 61999, and the firewall opens them on the addresses the account is reached at.",
      ),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Add a port" }));
    await user.type(screen.getByRole("textbox", { name: "In the container, row 1" }), "80");
    const host = screen.getByRole("textbox", { name: "On the server, row 1" });
    await user.type(host, "8080");
    // The problem shows once the person leaves the field.
    expect(host).not.toHaveAttribute("aria-invalid");
    await user.tab();
    expect(host).toHaveAttribute("aria-invalid", "true");
    expect(
      screen.getByText("Choose host ports from 57000 to 61999 for the rows marked."),
    ).toBeInTheDocument();
    await user.clear(host);
    await user.type(host, "57080");
    expect(host).not.toHaveAttribute("aria-invalid");
    await user.click(screen.getByRole("checkbox", { name: "Open in the firewall" }));
    // The account's addresses are where it opens, so there's none to choose.
    expect(screen.queryByRole("textbox", { name: "Address, row 1" })).not.toBeInTheDocument();
    await user.type(screen.getByRole("textbox", { name: "Who it lets in, row 1" }), "10.8.0.0/24");
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    await waitFor(() => expect(bodies(sent, "POST", "/api/v1/containers/apps")).toHaveLength(1));
    expect(bodies(sent, "POST", "/api/v1/containers/apps")[0]?.body).toMatchObject({
      spec: {
        ports: [{ host: 57080, container: 80, protocol: "tcp", open: true, from: ["10.8.0.0/24"] }],
      },
      scope: { level: "account", id: "acct_01jq0000000000000000000001" },
    });
  });

  it("says what is wrong with a field once it is left, or the form sent", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "POST /api/v1/containers/apps": () => preview("chg_install"),
    });
    render("/containers/install", api);
    await user.type(await screen.findByRole("textbox", { name: /^Image/ }), "nginx:1.27");
    // Rows and fields that were just added aren't wrong yet.
    await user.click(screen.getByRole("button", { name: "Add a port" }));
    await user.click(screen.getByRole("button", { name: "Add a volume" }));
    await user.click(screen.getByRole("switch", { name: "It has a web interface" }));
    const container = screen.getByRole("textbox", { name: "In the container, row 1" });
    const webPort = screen.getByRole("textbox", { name: "Its port in the container" });
    expect(screen.queryByText(/Ports are numbers from 1 to 65535/)).toBeNull();
    expect(screen.queryByText(/Paths start with a slash/)).toBeNull();
    expect(screen.queryByText(/Give the port the web interface listens on/)).toBeNull();
    expect(container).not.toHaveAttribute("aria-invalid");
    // Leaving a field empty says so, for that field alone.
    await user.click(container);
    await user.tab();
    expect(container).toHaveAttribute("aria-invalid", "true");
    expect(screen.getByRole("textbox", { name: "On the server, row 1" })).not.toHaveAttribute(
      "aria-invalid",
    );
    expect(screen.getByText(/Ports are numbers from 1 to 65535/)).toBeInTheDocument();
    await user.click(webPort);
    await user.tab();
    expect(screen.getByText(/Give the port the web interface listens on/)).toBeInTheDocument();
    // Sending the form shows the rest.
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(screen.getByRole("textbox", { name: "On the server, row 1" })).toHaveAttribute(
      "aria-invalid",
      "true",
    );
    expect(screen.getByText(/Paths start with a slash/)).toBeInTheDocument();
    expect(bodies(sent, "POST", "/api/v1/containers/apps")).toEqual([]);
  });

  it("lets only the networks named reach an open port", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "POST /api/v1/containers/apps": () => preview("chg_install"),
    });
    render("/containers/install", api);
    await user.type(await screen.findByRole("textbox", { name: /^Image/ }), "jellyfin/jellyfin");
    await user.click(screen.getByRole("button", { name: "Add a port" }));
    await user.type(screen.getByRole("textbox", { name: "On the server, row 1" }), "8920");
    await user.type(screen.getByRole("textbox", { name: "In the container, row 1" }), "8920");
    // Who it lets in is asked once the port is open.
    expect(
      screen.queryByRole("textbox", { name: "Who it lets in, row 1" }),
    ).not.toBeInTheDocument();
    await user.click(screen.getByRole("checkbox", { name: "Open in the firewall" }));
    const from = screen.getByRole("textbox", { name: "Who it lets in, row 1" });
    expect(from).toHaveAttribute("placeholder", "Everyone, or networks such as 192.168.1.0/24");
    await user.type(from, "192.168.1.0/24, the office");
    expect(from).not.toHaveAttribute("aria-invalid");
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(from).toHaveAttribute("aria-invalid", "true");
    expect(
      screen.getByText(
        "Name networks such as 192.168.1.0/24 or single addresses, separated by commas, up to 16 for a port. Fix the rows marked.",
      ),
    ).toBeInTheDocument();
    expect(bodies(sent, "POST", "/api/v1/containers/apps")).toEqual([]);
    await user.clear(from);
    await user.type(from, "192.168.1.0/24, 2001:db8:1::/48");
    // It listens on every one of the server's addresses, or the one given.
    const address = screen.getByRole("textbox", { name: "Address, row 1" });
    expect(address).toHaveAttribute("placeholder", "Every address");
    await user.type(address, "192.168.1.300");
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(address).toHaveAttribute("aria-invalid", "true");
    expect(
      screen.getByText(
        "An address is one of the server's, such as 192.168.1.10 or 2001:db8::10, or nothing for every one. Fix the rows marked.",
      ),
    ).toBeInTheDocument();
    expect(bodies(sent, "POST", "/api/v1/containers/apps")).toEqual([]);
    await user.clear(address);
    await user.type(address, "192.168.1.10");
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    await waitFor(() => expect(bodies(sent, "POST", "/api/v1/containers/apps")).toHaveLength(1));
    expect(bodies(sent, "POST", "/api/v1/containers/apps")[0]?.body).toMatchObject({
      spec: {
        ports: [
          {
            host: 8920,
            container: 8920,
            protocol: "tcp",
            open: true,
            address: "192.168.1.10",
            from: ["192.168.1.0/24", "2001:db8:1::/48"],
          },
        ],
      },
    });
  });

  it("gives it a database the Databases module makes", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "POST /api/v1/containers/apps": () => preview("chg_install"),
    });
    render("/containers/install", api);
    await user.type(
      await screen.findByRole("textbox", { name: /^Image/ }),
      "ghcr.io/paperless-ngx/paperless-ngx:2",
    );
    await user.click(screen.getByRole("button", { name: "More settings" }));
    await user.click(screen.getByRole("combobox", { name: "What it speaks" }));
    await user.click(await screen.findByRole("option", { name: "PostgreSQL" }));
    await user.type(screen.getByRole("textbox", { name: /^Database name/ }), "paperless");
    await user.type(
      screen.getByRole("textbox", { name: /^Variables for the connection/ }),
      "PAPERLESS_DBHOST=host{enter}PAPERLESS_DBPASS=secret",
    );
    expect(screen.queryByText(/Line 2 doesn't say what it holds/)).toBeNull();
    await user.tab();
    expect(screen.getByText(/Line 2 doesn't say what it holds/)).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(bodies(sent, "POST", "/api/v1/containers/apps")).toEqual([]);
    const vars = screen.getByRole("textbox", { name: /^Variables for the connection/ });
    await user.clear(vars);
    await user.type(vars, "PAPERLESS_DBHOST=host{enter}PAPERLESS_DBPASS=password");
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    await waitFor(() => expect(bodies(sent, "POST", "/api/v1/containers/apps")).toHaveLength(1));
    expect(bodies(sent, "POST", "/api/v1/containers/apps")[0]?.body).toMatchObject({
      spec: {
        name: "paperless-ngx",
        database: {
          name: "paperless",
          family: "postgresql",
          env: { PAPERLESS_DBHOST: "host", PAPERLESS_DBPASS: "password" },
        },
      },
    });
  });

  it("asks for a name and an image before anything is sent", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel();
    render("/containers/install", api);
    await user.click(await screen.findByRole("button", { name: "Preview the change" }));
    expect(screen.getByText("Name the image to run.")).toBeInTheDocument();
    expect(screen.getByText("Give it a name.")).toBeInTheDocument();
    expect(bodies(sent, "POST", "/api/v1/containers/apps")).toEqual([]);
  });

  it("warns before an app gets every privilege, and sends the warning accepted", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "POST /api/v1/containers/apps": () => preview("chg_privileged"),
    });
    render("/containers/install", api);
    await user.type(await screen.findByRole("textbox", { name: /^Image/ }), "ghcr.io/x/disks");
    await user.click(screen.getByRole("button", { name: "More settings" }));
    await user.click(
      screen.getByRole("checkbox", { name: "Run with every privilege of the server" }),
    );
    expect(screen.getByText("A privileged app can take over the server")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(screen.getByText("Accept the warnings above to go ahead.")).toBeInTheDocument();
    expect(bodies(sent, "POST", "/api/v1/containers/apps")).toEqual([]);
    await user.click(
      screen.getByRole("checkbox", { name: "I understand the risk and want to go ahead" }),
    );
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    await screen.findByRole("dialog", { name: "Install disks" });
    const [request] = bodies(sent, "POST", "/api/v1/containers/apps");
    expect(request?.body).toMatchObject({
      spec: { name: "disks", privileged: true, acceptRisks: ["privileged"] },
    });
  });

  it("shows what the panel found wrong with the settings", async () => {
    const user = userEvent.setup();
    const { api } = panel({
      "POST /api/v1/containers/apps": () =>
        json(
          {
            type: "about:blank",
            status: 409,
            code: "containers.port_taken",
            title: "Conflict",
            detail: "Port 8096/tcp is already published by emby.",
            params: { port: "8096", protocol: "tcp", owner: "emby" },
          },
          409,
        ),
    });
    render("/containers/install", api);
    await user.type(await screen.findByRole("textbox", { name: /^Image/ }), "jellyfin/jellyfin");
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(
      await screen.findByText("Port 8096/tcp is already published by emby."),
    ).toBeInTheDocument();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });
});

describe("installing an app from an Unraid template", () => {
  it("turns the template into the app's settings, secrets and all", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "POST /api/v1/containers/templates/unraid": () =>
        json({
          spec: {
            name: "plex",
            image: "plexinc/pms-docker",
            ports: [{ host: 32400, container: 32400, protocol: "tcp" }],
            volumes: [{ type: "data", name: "config", path: "/config" }],
            secretEnvNames: ["PLEX_CLAIM"],
            source: "Unraid template Plex-Media-Server",
          },
          secrets: { PLEX_CLAIM: "claim-123" },
          warnings: [
            {
              code: "unraid.unraid_path",
              params: { path: "/data", source: "/mnt/user/media" },
              message: "/data mounts /mnt/user/media, a place on the Unraid server.",
            },
          ],
        }),
      "POST /api/v1/containers/apps": () => preview("chg_plex"),
    });
    render("/containers/install?source=template", api);
    const template = await screen.findByRole("textbox", { name: /^Template/ });
    fireEvent.change(template, {
      target: { value: "<Container><Repository>plexinc/pms-docker</Repository></Container>" },
    });
    await user.click(screen.getByRole("button", { name: "Read the template" }));
    // The warning is in the screens' words, filled in with the panel's values.
    expect(
      await screen.findByText(
        "/data mounts /mnt/user/media, a place on the Unraid server. Map it to a share or a directory of this server.",
      ),
    ).toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: /^Image/ })).toHaveValue("plexinc/pms-docker");
    expect(screen.getByRole("textbox", { name: /^Secret variables/ })).toHaveValue(
      "PLEX_CLAIM=claim-123",
    );
    expect(bodies(sent, "POST", "/api/v1/containers/templates/unraid")[0]?.body).toEqual({
      template: "<Container><Repository>plexinc/pms-docker</Repository></Container>",
      scope: { level: "server" },
    });
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    await screen.findByRole("dialog", { name: "Install plex" });
    expect(bodies(sent, "POST", "/api/v1/containers/apps")[0]?.body).toMatchObject({
      spec: {
        name: "plex",
        source: "Unraid template Plex-Media-Server",
        secretEnvNames: ["PLEX_CLAIM"],
      },
      secrets: { secretEnv: "PLEX_CLAIM=claim-123" },
    });
  });
});

describe("adding a compose stack", () => {
  it("checks the file, then sends the stack with its web interfaces and warnings", async () => {
    const user = userEvent.setup();
    const compose = "services:\n  web:\n    image: nginx:1.27\n    privileged: true\n";
    const { api, sent } = panel({
      "POST /api/v1/containers/compose/parse": () =>
        json({
          services: [
            {
              name: "web",
              image: "nginx:1.27",
              ports: [
                { host: 8080, container: 80, protocol: "tcp" },
                { hostIp: "127.0.0.1", host: 9000, container: 9000, protocol: "tcp" },
              ],
              webPorts: [80],
              privileged: true,
            },
          ],
          warnings: [
            {
              code: "compose.build",
              params: { service: "web" },
              message: "web: its build is left out and its image is pulled.",
            },
            { code: "compose.unknown", message: "A warning the screens have no words for." },
          ],
        }),
      "POST /api/v1/containers/stacks": () => preview("chg_stack", "containers.stack"),
    });
    render("/containers/install?source=compose", api);
    await user.type(await screen.findByRole("textbox", { name: /^Name/ }), "site");
    const editor = await screen.findByRole("textbox", { name: "Compose file" });
    const view = EditorView.findFromDOM(editor);
    act(() => view?.dispatch({ changes: { from: 0, insert: compose } }));
    await user.click(screen.getByRole("button", { name: "Check the file" }));
    const services = await screen.findByRole("table", { name: "Services" });
    expect(within(services).getByText("nginx:1.27")).toBeInTheDocument();
    expect(within(services).getByText("8080:80/tcp, 127.0.0.1:9000:9000/tcp")).toBeInTheDocument();
    expect(
      screen.getByText("web: its build is left out and its image is pulled."),
    ).toBeInTheDocument();
    expect(screen.getByText("A warning the screens have no words for.")).toBeInTheDocument();
    // A port on the loopback address is the server's alone.
    expect(
      screen.queryByRole("checkbox", {
        name: "Let other devices reach port 9000/tcp through the firewall",
      }),
    ).not.toBeInTheDocument();
    await user.click(screen.getByRole("checkbox", { name: "Publish web on port 80" }));
    await user.click(
      screen.getByRole("checkbox", {
        name: "Let other devices reach port 8080/tcp through the firewall",
      }),
    );
    await user.type(
      screen.getByRole("textbox", { name: "Who port 8080/tcp lets in" }),
      "192.168.1.0/24",
    );
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(screen.getByText("Accept the warnings above to go ahead.")).toBeInTheDocument();
    await user.click(
      screen.getByRole("checkbox", { name: "I understand the risk and want to go ahead" }),
    );
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    await screen.findByRole("dialog", { name: "Add the stack site" });
    expect(bodies(sent, "POST", "/api/v1/containers/compose/parse")[0]?.body).toEqual({
      compose,
      env: {},
      scope: { level: "server" },
    });
    expect(bodies(sent, "POST", "/api/v1/containers/stacks")[0]?.body).toEqual({
      spec: {
        name: "site",
        compose,
        env: {},
        web: [{ service: "web", port: 80, publish: true, access: "panel" }],
        openings: [{ port: 8080, protocol: "tcp", from: ["192.168.1.0/24"] }],
        updates: { policy: "notify" },
        acceptRisks: ["privileged"],
      },
      scope: { level: "server" },
    });
  });
});

/** A tab as the detail screen shows it, with the screens' messages. */
function renderTab(ui: ReactNode, api = panel().api, live = fakeLive()) {
  renderWithProviders(<ContainersScreen>{ui}</ContainersScreen>, {
    messages,
    api,
    live: live.live,
  });
  return live;
}

describe("the logs tab", () => {
  it("shows the output as it streams, and filters it", async () => {
    const user = userEvent.setup();
    const live = renderTab(<LogsTab kind="containers.app" resource={app()} />);
    expect(await screen.findByText("Nothing written yet")).toBeInTheDocument();
    const source = live.sources.find((s) => s.url.includes("/logs/stream"));
    expect(source?.url).toBe(
      "/api/v1/containers/apps/app_01jq0000000000000000000001/logs/stream?tail=200",
    );
    act(() => {
      source?.open();
      source?.emit("lines", {
        lines: [
          { time: "2026-10-19T10:00:00Z", stream: "stdout", text: "Startup complete" },
          { time: "2026-10-19T10:00:01Z", stream: "stderr", text: "Transcoder missing" },
        ],
      });
    });
    const log = screen.getByRole("log", { name: "Output of jellyfin" });
    expect(within(log).getByText("Startup complete")).toBeInTheDocument();
    expect(screen.getByText("Live")).toBeInTheDocument();
    await user.type(screen.getByRole("searchbox", { name: "Filter" }), "transcoder");
    expect(within(log).queryByText("Startup complete")).not.toBeInTheDocument();
    expect(within(log).getByText("Transcoder missing")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Pause" }));
    act(() =>
      source?.emit("lines", {
        lines: [{ time: "2026-10-19T10:00:02Z", stream: "stdout", text: "Transcoder found" }],
      }),
    );
    expect(screen.getByText("1 new line while paused")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Resume" }));
    expect(within(log).getByText("Transcoder found")).toBeInTheDocument();
  });

  it("keeps what it showed while the stream waits for a connection, and says so", async () => {
    const sources: FakeEventSource[] = [];
    const live = new LiveClient({
      open: (url) => {
        const source = new FakeEventSource(url);
        sources.push(source);
        return source as unknown as EventSource;
      },
      maxConnections: 1,
      pollInterval: 20,
    });
    renderTab(<LogsTab kind="containers.app" resource={app()} />, panel().api, { live, sources });
    const logs = () => sources.filter((s) => s.url.includes("/logs/stream")).at(-1);
    await waitFor(() => expect(logs()).toBeDefined());
    act(() => {
      logs()?.open();
      logs()?.emit("lines", {
        lines: [{ time: "2026-10-19T10:00:00Z", stream: "stdout", text: "Startup complete" }],
      });
    });
    expect(screen.getByText("Live")).toBeInTheDocument();
    // A stream asked for since takes the one connection there is.
    const off = live.subscribe("/api/v1/other/stream", ["changed"], { onEvent: () => {} });
    expect(await screen.findByText("Waiting for a connection")).toBeInTheDocument();
    await new Promise((resolve) => setTimeout(resolve, 60));
    expect(screen.getByText("Startup complete")).toBeInTheDocument();
    // Connected again, the stream starts over with the last lines.
    off();
    act(() => {
      logs()?.open();
      logs()?.emit("lines", {
        lines: [
          { time: "2026-10-19T10:00:00Z", stream: "stdout", text: "Startup complete" },
          { time: "2026-10-19T10:00:05Z", stream: "stdout", text: "Library scanned" },
        ],
      });
    });
    expect(screen.getByText("Live")).toBeInTheDocument();
    expect(screen.getAllByText("Startup complete")).toHaveLength(1);
    expect(screen.getByText("Library scanned")).toBeInTheDocument();
  });

  it("follows one service of a stack", async () => {
    const live = renderTab(<LogsTab kind="containers.stack" resource={stack} />);
    expect(await screen.findByRole("combobox", { name: "Service" })).toHaveTextContent(
      "Every service",
    );
    expect(live.sources.map((s) => s.url)).toContain(
      "/api/v1/containers/stacks/stack_01jq0000000000000000000001/logs/stream?tail=200",
    );
  });
});

describe("the usage tab", () => {
  it("shows what each container uses, as the panel streams it", async () => {
    const live = renderTab(
      <UsageTab kind="containers.app" resource={app()} />,
      panel({
        "GET /api/v1/containers/apps/app_01jq0000000000000000000001/stats": () =>
          json({
            containers: [
              {
                container: "jellyfin",
                stats: {
                  cpuPercent: 25,
                  memoryBytes: 512 * 1024 * 1024,
                  memoryLimitBytes: 2 * 1024 * 1024 * 1024,
                  netRxBytes: 1000,
                  netTxBytes: 2000,
                  blockReadBytes: 0,
                  blockWriteBytes: 0,
                  pids: 12,
                  time: "2026-10-19T10:00:00Z",
                },
              },
            ],
          }),
      }).api,
    );
    const table = await screen.findByRole("table", { name: "What it uses now" });
    expect(within(table).getByText("25% of a CPU")).toBeInTheDocument();
    expect(within(table).getByText("12")).toBeInTheDocument();
    // Each measurement after the first comes over the stream.
    const source = await waitFor(() => {
      const found = live.sources.find((s) => s.url.includes("/stats/stream"));
      expect(found).toBeDefined();
      return found;
    });
    expect(source?.url).toBe("/api/v1/containers/apps/app_01jq0000000000000000000001/stats/stream");
    act(() => {
      source?.emit("stats", {
        containers: [
          {
            container: "jellyfin",
            stats: {
              cpuPercent: 50,
              memoryBytes: 512 * 1024 * 1024,
              netRxBytes: 1000,
              netTxBytes: 2000,
              blockReadBytes: 0,
              blockWriteBytes: 0,
              pids: 14,
              time: "2026-10-19T10:00:05Z",
            },
          },
        ],
      });
    });
    expect(await within(table).findByText("50% of a CPU")).toBeInTheDocument();
    expect(within(table).getByText("14")).toBeInTheDocument();
  });
});

describe("the updates tab", () => {
  it("says what the checks found, checks again, and updates through the preview", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "GET /api/v1/containers/apps/app_01jq0000000000000000000001/updates": (request) =>
        json({
          updates: [
            {
              image: "jellyfin/jellyfin:10.10",
              current: digest("a"),
              latest: new URL(request.url).searchParams.get("check") ? digest("d") : digest("c"),
              available: true,
              checkedAt: "2026-10-19T09:00:00Z",
            },
          ],
          snapshots: true,
        }),
      "POST /api/v1/containers/apps/app_01jq0000000000000000000001/actions/apply_update": () =>
        json(changeSet({ id: "chg_update", title: "Update jellyfin" })),
    });
    renderTab(<UpdatesTab kind="containers.app" resource={app()} />, api);
    const table = await screen.findByRole("table", { name: "Image and updates" });
    expect(within(table).getByText("A newer image is out")).toBeInTheDocument();
    expect(
      screen.getByText(/A snapshot of the data is taken before each update/),
    ).toBeInTheDocument();
    expect(within(table).getByText("sha256:cccccccccccc")).toBeInTheDocument();
    expect(screen.getByText("sha256:bbbbbbbbbbbb")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Check now" }));
    expect(await within(table).findByText("sha256:dddddddddddd")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Roll back" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Update now" }));
    await waitFor(() =>
      expect(
        bodies(
          sent,
          "POST",
          "/api/v1/containers/apps/app_01jq0000000000000000000001/actions/apply_update",
        )[0]?.search,
      ).toBe("?dryRun=true"),
    );
  });
});

describe("the updates tab without the Backups module", () => {
  it("promises no snapshot an update won't take", async () => {
    const { api } = panel({
      "GET /api/v1/containers/apps/app_01jq0000000000000000000001/updates": () =>
        json({
          updates: [
            {
              image: "jellyfin/jellyfin:10.10",
              current: digest("a"),
              latest: digest("a"),
              available: false,
              checkedAt: "2026-10-19T09:00:00Z",
            },
          ],
          snapshots: false,
        }),
    });
    renderTab(<UpdatesTab kind="containers.app" resource={app()} />, api);
    expect(await screen.findByText(/turn on the Backups module/)).toBeInTheDocument();
    expect(screen.queryByText(/A snapshot of the data is taken before each update/)).toBeNull();
  });
});

describe("the console tab", () => {
  class FakeWebSocket {
    static CONNECTING = 0;
    static OPEN = 1;
    static urls: string[] = [];
    readyState = 0;
    binaryType = "blob";
    constructor(url: URL | string) {
      FakeWebSocket.urls.push(String(url));
    }
    addEventListener() {}
    send() {}
    close() {}
  }

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it("opens a shell in the container over a WebSocket when asked", async () => {
    vi.stubGlobal("WebSocket", FakeWebSocket);
    const user = userEvent.setup();
    renderTab(<ConsoleTab kind="containers.app" resource={app()} />);
    await user.type(await screen.findByRole("textbox", { name: /^User/ }), "root");
    await user.click(screen.getByRole("button", { name: "Open a shell" }));
    await waitFor(() => expect(FakeWebSocket.urls).toHaveLength(1));
    const url = new URL(FakeWebSocket.urls[0] ?? "");
    expect(url.protocol).toBe("ws:");
    expect(url.pathname).toBe("/api/v1/containers/apps/app_01jq0000000000000000000001/exec");
    expect(Object.fromEntries(url.searchParams)).toEqual({
      shell: "sh",
      cols: "80",
      rows: "24",
      user: "root",
    });
    expect(screen.getByRole("button", { name: "Close the shell" })).toBeInTheDocument();
  });

  it("says why there is no shell for an app that is stopped", async () => {
    renderTab(
      <ConsoleTab
        kind="containers.app"
        resource={app({
          status: { phase: "ready", container: { name: "jellyfin", state: "exited" } },
        } as Partial<Resource>)}
      />,
    );
    expect(
      await screen.findByText("It isn't running. Start it to open a shell in it."),
    ).toBeInTheDocument();
  });
});

describe("the engine settings", () => {
  it("show the engines, the defaults and the images with what uses them", async () => {
    render(
      "/settings/containers/engine",
      panel({
        "GET /api/v1/containers/runtimes": () =>
          json({
            engines: [
              {
                engine: "docker",
                name: "Docker Engine",
                runtime: "docker",
                running: true,
                info: {
                  runtime: "docker",
                  version: "27.3.1",
                  containers: 4,
                  running: 3,
                  images: 6,
                },
              },
            ],
          }),
        "GET /api/v1/containers/images": () =>
          json({
            engine: "docker",
            running: true,
            images: [
              {
                id: digest("e"),
                repoTags: ["jellyfin/jellyfin:10.10"],
                sizeBytes: 1_500_000_000,
                containers: 1,
                usedBy: ["jellyfin"],
              },
              { id: digest("f"), repoTags: ["nginx:1.25"], sizeBytes: 70_000_000, containers: 0 },
            ],
          }),
      }).api,
    );
    expect(
      await screen.findByRole("heading", { level: 1, name: "Container engine" }),
    ).toBeInTheDocument();
    expect(await screen.findByText("The engine runs with its defaults")).toBeInTheDocument();
    const engines = await screen.findByRole("table", { name: "Engines" });
    expect(within(engines).getByText("Docker Engine")).toBeInTheDocument();
    expect(within(engines).getByText("27.3.1")).toBeInTheDocument();
    const images = await screen.findByRole("table", { name: "Images the server's engine keeps" });
    expect(within(images).getByText("jellyfin")).toBeInTheDocument();
    expect(within(images).getByText("Nothing uses it")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Choose the settings" })).toHaveAttribute(
      "href",
      "/containers/engines/new",
    );
  });
});

describe("an app's screen", () => {
  it("shows what it runs and where, and leads with the update waiting", {
    timeout: axeTimeout(1),
  }, async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "GET /api/v1/containers/apps/app_01jq0000000000000000000001": () =>
        json(
          app({
            spec: {
              name: "jellyfin",
              image: "jellyfin/jellyfin:10.10",
              ports: [
                {
                  host: 8920,
                  container: 8920,
                  protocol: "tcp",
                  open: true,
                  from: ["192.168.1.0/24"],
                },
              ],
              volumes: [
                { type: "data", name: "config", path: "/config" },
                { type: "data", name: "cache", path: "/cache", excludeFromBackups: true },
                {
                  type: "host",
                  source: "/mnt/racksail/tank/media",
                  path: "/media",
                  readOnly: true,
                },
              ],
              web: { port: 8096, publish: true, access: "panel" },
              gpu: true,
            },
            status: {
              phase: "ready",
              observedGeneration: 1,
              engine: "docker",
              container: {
                name: "jellyfin",
                state: "running",
                health: "healthy",
                addresses: { racksail: "172.30.0.5" },
              },
              image: { reference: "docker.io/jellyfin/jellyfin:10.10", digest: digest("a") },
              update: { available: true, latest: digest("c") },
              volumes: [
                { name: "config", path: "/srv/racksail/apps/jellyfin/config" },
                { name: "cache", path: "/srv/racksail/apps/jellyfin/cache" },
                { name: "/media", path: "/mnt/racksail/tank/media" },
              ],
              web: { url: "https://media.example.com", local: "http://127.0.0.1:20001" },
            },
          } as Partial<Resource>),
        ),
      "POST /api/v1/containers/apps/app_01jq0000000000000000000001/actions/apply_update": () =>
        json(changeSet({ id: "chg_update", title: "Update jellyfin" })),
    });
    render("/containers/apps/app_01jq0000000000000000000001", api);
    expect(await screen.findByRole("heading", { level: 1, name: "jellyfin" })).toBeInTheDocument();
    expect(screen.getByText("Update available")).toBeInTheDocument();
    for (const tab of [
      "Overview",
      "Logs",
      "Console",
      "Usage",
      "Updates",
      "Settings",
      "History",
      "Events",
    ]) {
      expect(screen.getByRole("tab", { name: tab })).toBeInTheDocument();
    }
    expect(screen.getByText("Docker Engine")).toBeInTheDocument();
    expect(
      screen.getByText("The server's Intel or AMD graphics, through /dev/dri"),
    ).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /media\.example\.com/ })).toHaveAttribute(
      "href",
      "https://media.example.com",
    );
    expect(screen.getByText("Open to 192.168.1.0/24")).toBeInTheDocument();
    const volumes = screen.getByRole("table", { name: "Volumes" });
    expect(within(volumes).getByText("/srv/racksail/apps/jellyfin/config")).toBeInTheDocument();
    expect(within(volumes).getByText("Left out")).toBeInTheDocument();
    expect(within(volumes).getByText("Not part of the app's backups")).toBeInTheDocument();
    expect(screen.getByText("172.30.0.5")).toBeInTheDocument();
    expect(await axeViolations(document.body)).toEqual([]);
    await user.click(screen.getByRole("button", { name: "Update" }));
    await waitFor(() =>
      expect(
        bodies(
          sent,
          "POST",
          "/api/v1/containers/apps/app_01jq0000000000000000000001/actions/apply_update",
        )[0]?.search,
      ).toBe("?dryRun=true"),
    );
  });

  it("names a share it mounts as the share's own screens do, until its place is known", async () => {
    const shareKind = {
      ...containersKind("shares.share", "Share", "shares", "share"),
      module: "shares",
      path: "/api/v1/shares/shares",
      actions: [],
      ui: { icon: "folder", titleField: "name", columns: [] },
    } as Kind;
    const share = "share_01jq0000000000000000000001";
    const { api } = panel({
      "GET /api/v1/kinds": () =>
        json({ kinds: [appKind, stackKind, networkKind, engineKind, shareKind] }),
      [`GET /api/v1/shares/shares/${share}`]: () =>
        json({
          id: share,
          kind: "shares.share",
          scope: { level: "server" },
          generation: 1,
          revision: 1,
          createdAt: "2026-10-01T10:00:00Z",
          updatedAt: "2026-10-01T10:00:00Z",
          labels: {},
          spec: { name: "Media library" },
        }),
      "GET /api/v1/containers/apps/app_01jq0000000000000000000001": () =>
        json(
          app({
            spec: {
              name: "jellyfin",
              image: "jellyfin/jellyfin:10.10",
              volumes: [
                { type: "share", share, path: "/media", readOnly: true },
                { type: "share", share, folder: "TV Shows", path: "/tv" },
              ],
            },
          } as Partial<Resource>),
        ),
    });
    render("/containers/apps/app_01jq0000000000000000000001", api);
    const volumes = await screen.findByRole("table", { name: "Volumes" });
    expect(await within(volumes).findByText("Media library")).toBeInTheDocument();
    expect(await within(volumes).findByText("Media library/TV Shows")).toBeInTheDocument();
  });

  it("leads with starting it again when it is stopped", async () => {
    render(
      "/containers/apps/app_01jq0000000000000000000001",
      panel({
        "GET /api/v1/containers/apps/app_01jq0000000000000000000001": () =>
          json(
            app({
              spec: { name: "jellyfin", image: "jellyfin/jellyfin:10.10", stopped: true },
              status: {
                phase: "ready",
                observedGeneration: 1,
                container: { name: "jellyfin", state: "exited", exitCode: 0 },
              },
            } as Partial<Resource>),
          ),
      }).api,
    );
    expect(await screen.findByRole("button", { name: "Start" })).toBeInTheDocument();
    expect(screen.getAllByText("Stopped").length).toBeGreaterThan(0);
  });

  it("changes its settings from the revision it opened with, keeping its secrets", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "GET /api/v1/containers/apps/app_01jq0000000000000000000001": () =>
        json(
          app({
            spec: {
              name: "jellyfin",
              image: "jellyfin/jellyfin:10.10",
              secretEnv: "app_01jq0000000000000000000001/secretEnv.chg_1",
              secretEnvNames: ["API_KEY"],
              web: { port: 8096, publish: true, access: "panel", localPort: 20001 },
            },
          } as Partial<Resource>),
        ),
      "PUT /api/v1/containers/apps/app_01jq0000000000000000000001": () =>
        json(changeSet({ id: "chg_change", title: "Change jellyfin" })),
    });
    render("/containers/apps/app_01jq0000000000000000000001/edit", api);
    const name = await screen.findByRole("textbox", { name: /^Name/ });
    expect(name).toHaveValue("jellyfin");
    expect(name).toHaveAttribute("readonly");
    expect(screen.getByText(/It has API_KEY/)).toBeInTheDocument();
    const image = screen.getByRole("textbox", { name: /^Image/ });
    await user.clear(image);
    await user.type(image, "jellyfin/jellyfin:10.11");
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(await screen.findByRole("dialog", { name: "Change jellyfin" })).toBeInTheDocument();
    const [request] = bodies(sent, "PUT", "/api/v1/containers/apps/app_01jq0000000000000000000001");
    expect(request?.search).toBe("?dryRun=true");
    expect(request?.body).toMatchObject({
      revision: 3,
      spec: {
        name: "jellyfin",
        image: "jellyfin/jellyfin:10.11",
        secretEnv: "app_01jq0000000000000000000001/secretEnv.chg_1",
        secretEnvNames: ["API_KEY"],
        web: { port: 8096, publish: true, access: "panel", localPort: 20001 },
      },
    });
    expect(request?.body).not.toHaveProperty("secrets");
  });

  it("runs the action the inbox asked for through its preview", async () => {
    const { api, sent } = panel({
      "POST /api/v1/containers/apps/app_01jq0000000000000000000001/actions/apply_update": () =>
        json(changeSet({ id: "chg_update", title: "Update jellyfin" })),
    });
    render("/containers/apps/app_01jq0000000000000000000001?action=apply_update", api);
    await waitFor(() =>
      expect(
        bodies(
          sent,
          "POST",
          "/api/v1/containers/apps/app_01jq0000000000000000000001/actions/apply_update",
        ),
      ).toHaveLength(1),
    );
  });

  it("says when the app isn't there", async () => {
    render("/containers/apps/app_01jq0000000000000000000002");
    expect(
      await screen.findByRole("heading", { name: "This app doesn't exist" }),
    ).toBeInTheDocument();
  });
});

describe("a stack's screen", () => {
  it("shows its services and changes its settings beside the compose file", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "POST /api/v1/containers/compose/parse": () =>
        json({
          services: [
            {
              name: "app",
              image: "nextcloud",
              ports: [{ host: 8080, container: 80, protocol: "tcp" }],
              webPorts: [80],
            },
            { name: "db", image: "postgres:16" },
          ],
        }),
      "PUT /api/v1/containers/stacks/stack_01jq0000000000000000000001": () =>
        json(changeSet({ id: "chg_stack", title: "Change nextcloud" })),
    });
    render("/containers/stacks/stack_01jq0000000000000000000001", api);
    expect(await screen.findByRole("heading", { level: 1, name: "nextcloud" })).toBeInTheDocument();
    const services = screen.getByRole("table", { name: "Services" });
    expect(within(services).getByText("app")).toBeInTheDocument();
    expect(within(services).getByText("Stopped")).toBeInTheDocument();
    expect(screen.getByText("1 of 2 running")).toBeInTheDocument();
    expect(screen.getByRole("tab", { name: "Compose file" })).toBeInTheDocument();
    await user.click(screen.getByRole("tab", { name: "Settings" }));
    await user.type(await screen.findByRole("textbox", { name: /^Variables/ }), "TZ=UTC");
    await user.click(await screen.findByRole("checkbox", { name: "Publish app on port 80" }));
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(
      await screen.findByRole("dialog", { name: "Change the stack nextcloud" }),
    ).toBeInTheDocument();
    const [request] = bodies(
      sent,
      "PUT",
      "/api/v1/containers/stacks/stack_01jq0000000000000000000001",
    );
    expect(request?.body).toMatchObject({
      revision: 2,
      spec: {
        name: "nextcloud",
        env: { TZ: "UTC" },
        web: [{ service: "app", port: 80, publish: true, access: "panel" }],
      },
    });
    // What asks for nothing, such as ports nobody opened, is left out.
    expect((request?.body as { spec: object } | undefined)?.spec).not.toHaveProperty("openings");
  });

  it("opens an account's stack's ports to the networks named", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "GET /api/v1/containers/stacks/stack_01jq0000000000000000000001": () =>
        json({
          ...stack,
          spec: {
            ...(stack.spec as object),
            openings: [{ port: 57443, protocol: "tcp", from: ["192.168.1.0/24"] }],
          },
        }),
      "POST /api/v1/containers/compose/parse": () =>
        json({
          services: [
            {
              name: "app",
              image: "nextcloud",
              ports: [
                { host: 57080, container: 80, protocol: "tcp" },
                { host: 57443, container: 443, protocol: "tcp" },
              ],
            },
          ],
        }),
      "PUT /api/v1/containers/stacks/stack_01jq0000000000000000000001": () =>
        json(changeSet({ id: "chg_stack", title: "Change nextcloud" })),
    });
    render("/containers/stacks/stack_01jq0000000000000000000001", api);
    const openings = await screen.findByRole("table", { name: "Open ports" });
    expect(within(openings).getByText("57443")).toBeInTheDocument();
    expect(within(openings).getByText("Open to 192.168.1.0/24")).toBeInTheDocument();
    await user.click(screen.getByRole("tab", { name: "Settings" }));
    expect(
      await screen.findByText(
        /The firewall opens an account's ports on the addresses the account is reached at\./,
      ),
    ).toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: "Who port 57443/tcp lets in" })).toHaveValue(
      "192.168.1.0/24",
    );
    await user.click(
      screen.getByRole("checkbox", {
        name: "Let other devices reach port 57080/tcp through the firewall",
      }),
    );
    const from = screen.getByRole("textbox", { name: "Who port 57080/tcp lets in" });
    await user.type(from, "192.168.1");
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(from).toHaveAttribute("aria-invalid", "true");
    expect(
      bodies(sent, "PUT", "/api/v1/containers/stacks/stack_01jq0000000000000000000001"),
    ).toEqual([]);
    await user.clear(from);
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    await screen.findByRole("dialog", { name: "Change the stack nextcloud" });
    const [request] = bodies(
      sent,
      "PUT",
      "/api/v1/containers/stacks/stack_01jq0000000000000000000001",
    );
    // The port opened to everyone names no networks.
    const sentSpec = (request?.body as { spec?: { openings?: unknown } } | undefined)?.spec;
    expect(sentSpec?.openings).toEqual([
      { port: 57080, protocol: "tcp" },
      { port: 57443, protocol: "tcp", from: ["192.168.1.0/24"] },
    ]);
  });

  it("starts a new stack from the compose file", async () => {
    render("/containers/stacks/new");
    expect(
      await screen.findByRole("tab", { name: "From a compose file", selected: true }),
    ).toBeInTheDocument();
  });
});

describe("publishing a web interface", () => {
  it("puts the panel's sign-in in front unless everyone may reach it", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "POST /api/v1/containers/apps": () => preview("chg_install"),
    });
    render("/containers/install", api);
    await user.type(await screen.findByRole("textbox", { name: /^Image/ }), "nginx:1.27");
    await user.click(screen.getByRole("switch", { name: "It has a web interface" }));
    await user.type(screen.getByRole("textbox", { name: "Its port in the container" }), "80");
    expect(
      screen.getByRole("radio", { name: "Only people signed in to the panel who may use it" }),
    ).toBeChecked();
    await user.click(
      screen.getByRole("radio", { name: "Everyone, for interfaces with a sign-in of their own" }),
    );
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    await screen.findByRole("dialog", { name: "Install nginx" });
    expect(bodies(sent, "POST", "/api/v1/containers/apps")[0]?.body).toMatchObject({
      spec: { web: { port: 80, publish: true, access: "public" } },
    });
  });

  it("opens an interface without a name at its port, where the panel is open", async () => {
    const served = app({
      status: {
        phase: "ready",
        engine: "docker",
        container: { name: "jellyfin", state: "running" },
        web: { port: 62000, path: "/web/", local: "http://127.0.0.1:56000" },
      },
    } as Partial<Resource>);
    const { unmount } = render(
      "/containers/apps/app_01jq0000000000000000000001",
      panel({ "GET /api/v1/containers/apps/app_01jq0000000000000000000001": () => json(served) })
        .api,
    );
    expect(await screen.findByRole("link", { name: "localhost:62000/web/" })).toHaveAttribute(
      "href",
      "https://localhost:62000/web/",
    );
    expect(screen.getByRole("link", { name: "Open the web interface" })).toHaveAttribute(
      "href",
      "https://localhost:62000/web/",
    );
    unmount();

    const cloud = {
      ...stack,
      status: { ...(stack.status as object), web: [{ port: 62001 }, { port: 62001, path: "/a" }] },
    } as unknown as Resource;
    render(
      "/containers",
      panel({
        "GET /api/v1/core/accounts": accounts,
        "GET /api/v1/containers/apps": () => json({ items: [served] }),
        "GET /api/v1/containers/stacks": () => json({ items: [cloud] }),
      }).api,
    );
    const apps = await screen.findByRole("table", { name: "Apps" });
    expect(within(apps).getByRole("link", { name: "localhost:62000/web/" })).toBeInTheDocument();
    const stacks = await screen.findByRole("table", { name: "Compose stacks" });
    expect(within(stacks).getByRole("link", { name: "localhost:62001/" })).toBeInTheDocument();
    expect(within(stacks).getByRole("link", { name: "localhost:62001/a" })).toBeInTheDocument();
  });

  it("says why an interface isn't published yet, in the person's words", async () => {
    const waiting = app({
      status: {
        phase: "ready",
        engine: "docker",
        container: { name: "jellyfin", state: "running" },
        web: {
          local: "http://127.0.0.1:56000",
          note: "The web interface isn't published through the edge yet. Racksail publishes it again within a few minutes.",
          noteCode: "containers.not_published",
        },
      },
    } as Partial<Resource>);
    render(
      "/containers/apps/app_01jq0000000000000000000001",
      panel({
        "GET /api/v1/containers/apps/app_01jq0000000000000000000001": () => json(waiting),
      }).api,
    );
    expect(
      await screen.findByText(
        "The web interface isn't published through the edge yet. Racksail publishes it again within a few minutes.",
      ),
    ).toBeInTheDocument();
  });

  it("says who may reach a stack's interfaces only where they're published", async () => {
    const published = {
      ...stack,
      spec: {
        ...(stack.spec as object),
        web: [
          { service: "app", port: 80, publish: true, access: "public" },
          { service: "admin", port: 8080, publish: false },
        ],
      },
      status: { ...(stack.status as object), web: [{ port: 62000 }, {}] },
    } as unknown as Resource;
    render(
      "/containers/stacks/stack_01jq0000000000000000000001",
      panel({
        "GET /api/v1/containers/stacks/stack_01jq0000000000000000000001": () => json(published),
      }).api,
    );
    const web = await screen.findByRole("table", { name: "Web interfaces" });
    const rows = within(web).getAllByRole("row");
    expect(within(rows[1] as HTMLElement).getByRole("link")).toHaveAttribute(
      "href",
      "https://localhost:62000/",
    );
    expect(
      within(rows[1] as HTMLElement).getByText(
        "Everyone, for interfaces with a sign-in of their own",
      ),
    ).toBeInTheDocument();
    expect(within(rows[2] as HTMLElement).getByText("Not published")).toBeInTheDocument();
    expect(
      within(rows[2] as HTMLElement).queryByText(
        "Only people signed in to the panel who may use it",
      ),
    ).not.toBeInTheDocument();
  });
});

describe("the home card", () => {
  it("says how many apps run and what waits, in words that load with it", async () => {
    render("/");
    const card = await screen.findByRole("region", { name: "Apps" });
    expect(await within(card).findByText("1 of 1 running")).toBeInTheDocument();
    expect(within(card).getByText("1 compose stack")).toBeInTheDocument();
    expect(within(card).getByText("1 update waiting")).toBeInTheDocument();
    expect(within(card).getByRole("link", { name: "Open Containers" })).toHaveAttribute(
      "href",
      "/containers",
    );
  });
});

describe("an app that keeps stopping", () => {
  const said =
    "The container notes keeps stopping, and the engine keeps starting it again. It last said: Error: DATABASE_URL isn't set";
  const stopping = app({
    id: "app_01jq0000000000000000000002",
    spec: { name: "notes", image: "ghcr.io/example/notes:1" },
    status: {
      phase: "degraded",
      observedGeneration: 1,
      code: "containers.restarting_said",
      message: said,
      params: { container: "notes", lines: "Error: DATABASE_URL isn't set" },
      engine: "docker",
      container: { name: "notes", state: "running", restartCount: 41 },
    },
  } as Partial<Resource>);
  const failed = app({
    id: "app_01jq0000000000000000000003",
    spec: { name: "media", image: "jellyfin/jellyfin:10.10" },
    status: {
      phase: "failed",
      observedGeneration: 1,
      message:
        "the container media keeps stopping: the engine started it again 3 times as it started",
      engine: "docker",
      container: { name: "media", state: "restarting", restartCount: 3 },
    },
  } as Partial<Resource>);
  const routes = {
    "GET /api/v1/containers/apps": () => json({ items: [app(), stopping, failed] }),
    "GET /api/v1/containers/apps/app_01jq0000000000000000000002": () => json(stopping),
  };

  it("says so in the list beside its state, and an app that failed says that", async () => {
    render("/containers", panel(routes).api);
    const apps = await screen.findByRole("table", { name: "Apps" });
    const row = (name: string) => {
      const link = within(apps).getByRole("link", { name });
      return within(link.closest("tr") as HTMLElement);
    };
    expect(await row("notes").findByText("Keeps stopping")).toBeInTheDocument();
    expect(row("notes").getByText("Running")).toBeInTheDocument();
    expect(row("media").getByText("Failed")).toBeInTheDocument();
    expect(row("media").queryByText("Keeps stopping")).toBeNull();
    expect(row("jellyfin").queryByText("Keeps stopping")).toBeNull();
    expect(row("jellyfin").queryByText("Degraded")).toBeNull();
  });

  it("says why on its screen, with what it last wrote", async () => {
    render("/containers/apps/app_01jq0000000000000000000002", panel(routes).api);
    expect(await screen.findByRole("heading", { level: 1, name: "notes" })).toBeInTheDocument();
    expect(screen.getByText(said)).toBeInTheDocument();
    expect(screen.getByText("Degraded")).toBeInTheDocument();
    expect(screen.getAllByText("Keeps stopping").length).toBeGreaterThan(0);
    expect(screen.getByText("41")).toBeInTheDocument();
  });

  it("needs a look on the home card, which doesn't count it as running", async () => {
    render("/", panel(routes).api);
    const card = await screen.findByRole("region", { name: "Apps" });
    expect(await within(card).findByText("1 of 3 running")).toBeInTheDocument();
    expect(within(card).getByText("2 need a look")).toBeInTheDocument();
  });
});

describe("an account's apps", () => {
  it("lists the account's apps and stacks on its screen", async () => {
    const account = "acct_01jq0000000000000000000001";
    const { api, sent } = panel({
      "GET /api/v1/kinds": () =>
        json({ kinds: [appKind, stackKind, networkKind, engineKind, accountKind] }),
      "GET /api/v1/kinds/core.account": () => json(accountKind),
      [`GET /api/v1/core/accounts/${account}`]: () =>
        json({
          id: account,
          kind: "core.account",
          scope: { level: "account", id: account },
          revision: 1,
          generation: 1,
          createdAt: "2026-10-01T10:00:00Z",
          spec: { name: "Acme" },
          status: { phase: "ready" },
        }),
      [`GET /api/v1/core/accounts/${account}/history`]: () => json({ versions: [] }),
      "GET /api/v1/operations": () => json({ operations: [] }),
    });
    render(`/core/accounts/${account}`, api);
    await userEvent.click(await screen.findByRole("tab", { name: "Apps" }));
    const apps = await screen.findByRole("table", { name: "Apps" });
    expect(within(apps).getByRole("link", { name: "jellyfin" })).toBeInTheDocument();
    expect(within(apps).queryByRole("columnheader", { name: "Owner" })).not.toBeInTheDocument();
    expect(await screen.findByRole("table", { name: "Compose stacks" })).toBeInTheDocument();
    expect(screen.getByText(/They publish ports from 57000 to 61999\./)).toBeInTheDocument();
    const lists = sent.filter(
      (s) =>
        s.method === "GET" &&
        (s.path === "/api/v1/containers/apps" || s.path === "/api/v1/containers/stacks") &&
        s.search.includes("scope="),
    );
    expect(new Set(lists.map((s) => s.path))).toEqual(
      new Set(["/api/v1/containers/apps", "/api/v1/containers/stacks"]),
    );
    for (const s of lists) {
      expect(new URLSearchParams(s.search).get("scope")).toBe(`account:${account}`);
    }
  });
});

describe("the module's entry", () => {
  it("gives apps and stacks screens of their own, and new ones the install screen", () => {
    const paths = (containers.routes ?? []).map((r) => r.path);
    expect(paths).toEqual(
      expect.arrayContaining([
        "/apps/new",
        "/apps/$appId",
        "/apps/$appId/edit",
        "/stacks/new",
        "/stacks/$stackId",
        "/stacks/$stackId/edit",
      ]),
    );
    // The screens show their own tabs, so the module adds none to its kinds.
    expect(
      (containersRest.tabs ?? []).filter((t) => t.kinds.some((k) => k.startsWith("containers."))),
    ).toEqual([]);
  });

  it("lets an update waiting in the inbox be applied from there", () => {
    const [provider] = containersRest.inbox ?? [];
    const actions =
      provider?.actions({
        id: "containers:update:app_1",
        source: "containers",
        code: "update_available",
        category: "update",
        severity: "info",
        title: "An update for jellyfin is out",
        time: "2026-10-19T10:00:00Z",
        kind: "containers.app",
        subject: "app_1",
        scope: { level: "server" },
        version: "1",
        actions: [],
      } as never) ?? [];
    const navigate = vi.fn();
    void actions[0]?.run({ navigate, item: {} as never });
    expect(navigate).toHaveBeenCalledWith("/containers/apps/app_1?action=apply_update");
    expect(actions[0]?.permission).toBe("containers.app.apply_update");
  });
});
