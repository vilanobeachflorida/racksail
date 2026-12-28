import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ComponentType } from "react";
import type { MessageDescriptor } from "react-intl";
import { afterEach, describe, expect, it, vi } from "vitest";
import { ModulesProvider } from "@/app/modules";
import screensCatalog from "@/app/screens/messages/en.json";
import type { Kind, Resource } from "@/app/screens/resources/kinds";
import type { ApiClient } from "@/lib/api/client";
import { shellMessages } from "@/lib/i18n";
import type { ResourceContext } from "@/modules/types";
import { fakeApi, fakeLive, json, renderWithProviders } from "@/test/render";
import { changeSet } from "@/test/resources";
import { type EngineInfo, ownerLabel, switchTargets } from "./api";
import Connect from "./connect";
import DatabasesCard from "./home-card";
import databases from "./index";
import catalogEntry from "./messages/en.json";
import catalogRest from "./messages/rest/en.json";
import screensOwn from "./messages/screens/en.json";
import NewDatabase from "./new-database";
import DatabasesOverview from "./overview";
import Password from "./password";
import databasesRest from "./rest";
import ServerConnect from "./server-connect";
import SlowQueries from "./slow-queries";
import SwitchEngine from "./switch-engine";

const catalog = { ...catalogEntry, ...catalogRest };

const messages = { ...shellMessages, ...screensCatalog, ...catalog, ...screensOwn };

afterEach(() => {
  vi.restoreAllMocks();
});

/** A kind of the module, as the panel describes it, with what the screens read. */
function kind(name: string, plural: string, prefix: string, path: string): Kind {
  return {
    name,
    module: "databases",
    title: name,
    plural,
    prefix,
    path,
    description: "For tests.",
    scope: "account",
    risks: { create: "low", update: "medium", delete: "medium" },
    actions: [],
    indexes: [],
    events: [],
    backup: { covered: true },
    ui: { titleField: "name" },
    spec: { type: "object", properties: {} },
    status: { type: "object", properties: {} },
    inputs: {},
    outputs: {},
  } as unknown as Kind;
}

const kinds = [
  kind("databases.server", "servers", "dbserver", "/api/v1/databases/servers"),
  kind("databases.database", "databases", "db", "/api/v1/databases/databases"),
  kind("databases.user", "users", "dbuser", "/api/v1/databases/users"),
  kind("databases.adminer", "adminer", "adminer", "/api/v1/databases/adminer"),
];

function resource(id: string, spec: unknown, status: unknown, extra: Partial<Resource> = {}) {
  return {
    id,
    kind: "databases.server",
    scope: { level: "server" },
    generation: 1,
    revision: 3,
    createdAt: "2026-10-01T10:00:00Z",
    updatedAt: "2026-10-18T09:30:00Z",
    labels: {},
    spec,
    status,
    ...extra,
  } as unknown as Resource;
}

const mariadb = resource(
  "dbserver_01",
  {
    name: "main",
    engine: "mariadb",
    version: "11.8",
    port: 3306,
    slowQueries: { thresholdMs: 1000 },
  },
  {
    phase: "ready",
    engine: "mariadb",
    version: "11.8",
    running: true,
    databases: 2,
    sizeBytes: 52_000_000,
    socket: "/run/racksail-db/main/mysqld.sock",
    slowCheckedAt: "2026-10-18T09:00:00Z",
    slowQueries: [
      {
        id: "a1b2c3d4e5f60718",
        fingerprint: "select * from orders where customer_id = ? order by created_at desc limit ?",
        example: "SELECT * FROM orders WHERE customer_id = ? ORDER BY created_at DESC LIMIT ?",
        database: "acme_shop",
        user: "acme_shop",
        count: 12,
        totalMs: 30_000,
        maxMs: 4_200,
        rowsRead: 600_000,
        rowsSent: 120,
        firstSeen: "2026-10-15T09:00:00Z",
        lastSeen: "2026-10-18T08:55:00Z",
        suggestions: [
          "CREATE INDEX `idx_orders_customer_id_created_at` ON `orders` (`customer_id`, `created_at`);",
        ],
      },
    ],
  },
);

/** The machines Racksail runs on, which most versions run on. */
const everywhere = ["amd64", "arm64"];

const engines: EngineInfo[] = [
  {
    id: "mariadb",
    title: "MariaDB",
    family: "mysql",
    port: 3306,
    source: "debian",
    default: true,
    versions: [
      {
        version: "11.8",
        default: true,
        installed: true,
        source: "debian",
        architectures: everywhere,
      },
      { version: "11.4", source: "archive", architectures: ["amd64"] },
      { version: "10.11", source: "archive", architectures: ["amd64"] },
    ],
  },
  {
    id: "mysql",
    title: "MySQL",
    family: "mysql",
    port: 3306,
    source: "archive",
    versions: [
      { version: "8.4", default: true, source: "archive", architectures: everywhere },
      { version: "8.0", source: "archive", architectures: everywhere },
    ],
  },
  {
    id: "percona",
    title: "Percona Server",
    family: "mysql",
    port: 3306,
    source: "archive",
    versions: [
      { version: "8.4", default: true, source: "archive", architectures: ["amd64"] },
      { version: "8.0", source: "archive", architectures: ["amd64"] },
    ],
  },
  {
    id: "postgresql",
    title: "PostgreSQL",
    family: "postgresql",
    port: 5432,
    source: "pgdg",
    versions: [
      { version: "18", source: "pgdg", architectures: everywhere },
      { version: "17", default: true, source: "pgdg", architectures: everywhere },
      { version: "16", source: "pgdg", architectures: everywhere },
    ],
  },
  {
    id: "valkey",
    title: "Valkey",
    family: "keyvalue",
    port: 6379,
    source: "debian",
    versions: [{ version: "8.1", default: true, source: "debian", architectures: everywhere }],
  },
];

/** Renders a part of the module where its links work, against a fake API. */
function renderPart<P extends object>(
  Part: ComponentType<P>,
  props: P,
  api: ApiClient = fakeApi(),
  shown: Record<string, string> = messages,
  live = fakeLive().live,
) {
  const root = createRootRoute({ component: () => <Part {...props} /> });
  const router = createRouter({
    routeTree: root,
    history: createMemoryHistory({ initialEntries: ["/"] }),
  });
  return renderWithProviders(<RouterProvider router={router} />, { api, messages: shown, live });
}

/** Every message the module's entry names, wherever it shows. */
function descriptors(): MessageDescriptor[] {
  const out: MessageDescriptor[] = [databases.name, databasesRest.description];
  for (const n of databases.nav ?? []) out.push(n.label);
  for (const r of databases.routes ?? []) out.push(r.title);
  for (const c of databases.homeCards ?? []) out.push(c.title);
  for (const s of databasesRest.settings ?? []) {
    out.push(s.title);
    if (s.description) out.push(s.description);
  }
  for (const c of databasesRest.commands ?? []) out.push(c.label);
  for (const t of databasesRest.tabs ?? []) out.push(t.title);
  for (const c of databasesRest.resourceCommands ?? []) out.push(c.label);
  for (const h of databasesRest.assistantHints ?? [])
    out.push(h.description, ...(h.examples ?? []));
  for (const p of databasesRest.inbox ?? []) {
    for (const a of p.actions({
      id: "databases.quota_warning.db_01",
      code: "quota_warning",
      source: "databases",
      subject: "db_01",
      category: "resource",
      severity: "warning",
      scope: { level: "account", id: "acct_01" },
      time: "2026-10-18T09:00:00Z",
      title: "acme_shop is close to its quota",
      version: "quota_warning8",
      actions: [],
    })) {
      out.push(a.label);
    }
  }
  return out;
}

describe("the databases module", () => {
  it("has every message its entry names", () => {
    const missing = descriptors()
      .map((d) => String(d.id))
      .filter((id) => !Object.hasOwn(catalog, id));
    expect(missing).toEqual([]);
  });

  it("keeps its messages under its own id, each in one catalog", () => {
    for (const id of [...Object.keys(catalog), ...Object.keys(screensOwn)]) {
      expect(id.startsWith("databases.") || id.startsWith("error.databases."), id).toBe(true);
    }
    expect(Object.keys(screensOwn).filter((id) => Object.hasOwn(catalog, id))).toEqual([]);
    expect(Object.keys(screensOwn).filter((id) => id.startsWith("error."))).toEqual([]);
  });

  it("has the inbox's words for every item it finds", () => {
    for (const code of ["quota_warning", "write_locked", "index_suggestions"]) {
      expect(Object.hasOwn(catalog, `databases.inbox.${code}`), code).toBe(true);
      expect(Object.hasOwn(catalog, `databases.inbox.${code}.message`), code).toBe(true);
    }
  });

  it("knows where a server can switch to", () => {
    const names = (engine: string, version: string) =>
      switchTargets(engines, engine, version).map((t) => `${t.engine} ${t.version}`);
    expect(names("mariadb", "11.8")).toEqual([
      "mysql 8.4",
      "mysql 8.0",
      "percona 8.4",
      "percona 8.0",
    ]);
    expect(names("mariadb", "10.11")).toEqual([
      "mariadb 11.8",
      "mariadb 11.4",
      "mysql 8.4",
      "mysql 8.0",
      "percona 8.4",
      "percona 8.0",
    ]);
    expect(names("mysql", "8.4")).toEqual([
      "mariadb 11.8",
      "mariadb 11.4",
      "mariadb 10.11",
      "percona 8.4",
      "percona 8.0",
    ]);
    expect(names("mysql", "8.0")).toEqual([
      "mariadb 11.8",
      "mariadb 11.4",
      "mariadb 10.11",
      "mysql 8.4",
      "percona 8.4",
      "percona 8.0",
    ]);
    expect(names("percona", "8.4")).toEqual([
      "mariadb 11.8",
      "mariadb 11.4",
      "mariadb 10.11",
      "mysql 8.4",
      "mysql 8.0",
    ]);
    expect(names("postgresql", "16")).toEqual(["postgresql 18", "postgresql 17"]);
    expect(names("postgresql", "18")).toEqual([]);
    expect(names("valkey", "8.1")).toEqual([]);
  });
});

describe("a server's slow queries", () => {
  it("shows the slowest kinds of query with the indexes that would help", async () => {
    renderPart(SlowQueries, { kind: "databases.server", resource: mariadb } as ResourceContext);
    const list = await screen.findByRole("list", {
      name: "The slowest kinds of query, slowest in all first",
    });
    const [item] = within(list).getAllByRole("listitem");
    if (!item) {
      throw new Error("no slow query is listed");
    }
    expect(item).toHaveTextContent("select * from orders where customer_id = ?");
    expect(item).toHaveTextContent("acme_shop");
    expect(item).toHaveTextContent("An index would help");
    expect(item).toHaveTextContent("CREATE INDEX `idx_orders_customer_id_created_at`");
    expect(within(item).getByRole("button", { name: "Copy the statement" })).toBeInTheDocument();
    expect(screen.getByText(/Queries slower than 1 \S+ are recorded/)).toBeInTheDocument();
  });

  it("loads the words of its screens with them", async () => {
    const cache = resource("dbserver_03", { name: "cache", engine: "valkey" }, { phase: "ready" });
    renderPart(
      SlowQueries,
      { kind: "databases.server", resource: cache } as ResourceContext,
      fakeApi(),
      { ...shellMessages, ...screensCatalog, ...catalog },
    );
    expect(await screen.findByText("Caches have no slow queries")).toBeInTheDocument();
  });

  it("says so when there are none, and that caches have none", async () => {
    const quiet = resource(
      "dbserver_02",
      { name: "quiet", engine: "postgresql", version: "17" },
      { phase: "ready", slowQueries: [] },
    );
    const { unmount } = renderPart(SlowQueries, {
      kind: "databases.server",
      resource: quiet,
    } as ResourceContext);
    expect(await screen.findByText("No slow queries this week")).toBeInTheDocument();
    unmount();
    const cache = resource("dbserver_03", { name: "cache", engine: "valkey" }, { phase: "ready" });
    renderPart(SlowQueries, { kind: "databases.server", resource: cache } as ResourceContext);
    expect(await screen.findByText("Caches have no slow queries")).toBeInTheDocument();
  });
});

describe("switching a server's engine", () => {
  it("checks the switch first and previews it", async () => {
    let sent: { query: string; body: unknown } | undefined;
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds }),
      "GET /api/v1/databases/engines": () => json({ engines }),
      "GET /api/v1/databases/servers/dbserver_01/compatibility": (request) => {
        const url = new URL(request.url);
        return json({
          from: "MariaDB 11.8",
          to: `${url.searchParams.get("engine")} ${url.searchParams.get("version")}`,
          problems: [
            {
              blocking: false,
              code: "myisam_tables",
              message: "2 MyISAM tables move as they are, without transactions",
              count: 2,
            },
          ],
        });
      },
      "POST /api/v1/databases/servers/dbserver_01/actions/switch_engine": async (request) => {
        sent = { query: new URL(request.url).search, body: await request.json() };
        return json(changeSet({ title: "Switch main to MySQL 8.4" }));
      },
    });
    renderPart(
      SwitchEngine,
      { kind: "databases.server", resource: mariadb } as ResourceContext,
      api,
    );
    await userEvent.click(await screen.findByRole("combobox", { name: "Switch to" }));
    await userEvent.click(await screen.findByRole("option", { name: "MySQL 8.4" }));
    expect(
      await screen.findByText("2 MyISAM tables move as they are, without transactions"),
    ).toBeInTheDocument();
    const button = screen.getByRole("button", { name: "Switch to MySQL 8.4" });
    // Warnings are accepted before the switch can go on.
    expect(button).toBeDisabled();
    await userEvent.click(
      screen.getByRole("checkbox", { name: "Switch in spite of the warnings" }),
    );
    await userEvent.click(button);
    await waitFor(() => expect(sent).toBeDefined());
    expect(sent?.query).toContain("dryRun=true");
    expect(sent?.body).toEqual({ engine: "mysql", version: "8.4", acceptWarnings: true });
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
  });

  it("stops at what blocks it", async () => {
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds }),
      "GET /api/v1/databases/engines": () => json({ engines }),
      "GET /api/v1/databases/servers/dbserver_01/compatibility": () =>
        json({
          from: "MariaDB 11.8",
          to: "MySQL 8.0",
          problems: [
            {
              blocking: true,
              code: "aria_tables",
              message: "3 Aria tables need converting to InnoDB first; only MariaDB has Aria",
              count: 3,
            },
          ],
        }),
    });
    renderPart(
      SwitchEngine,
      { kind: "databases.server", resource: mariadb } as ResourceContext,
      api,
    );
    await userEvent.click(await screen.findByRole("combobox", { name: "Switch to" }));
    await userEvent.click(await screen.findByRole("option", { name: "MySQL 8.0" }));
    expect(
      await screen.findByText(
        "3 Aria tables need converting to InnoDB first; only MariaDB has Aria",
      ),
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Switch to MySQL 8.0" })).toBeDisabled();
    expect(screen.queryByRole("checkbox")).not.toBeInTheDocument();
  });
});

describe("a database's Connect tab", () => {
  const db = resource(
    "db_01",
    { name: "acme_shop", server: "dbserver_01", quotaBytes: 100_000_000 },
    { phase: "ready", sizeBytes: 85_000_000, quotaPercent: 85, warning: true },
    { kind: "databases.database", scope: { level: "account", id: "acct_01" } },
  );
  const user = resource(
    "dbuser_01",
    {
      username: "acme_shop",
      server: "dbserver_01",
      password: "dbuser_01/password",
      grants: [{ database: "db_01", access: "all" }],
    },
    { phase: "ready" },
    { kind: "databases.user" },
  );

  it("says where to connect and opens the database in Adminer", async () => {
    const tab = { opener: {} as unknown, location: { href: "" }, close: vi.fn() };
    vi.spyOn(window, "open").mockReturnValue(tab as unknown as Window);
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds }),
      "GET /api/v1/databases/servers/dbserver_01": () => json(mariadb),
      "GET /api/v1/databases/users": () => json({ items: [user] }),
      "POST /api/v1/databases/databases/db_01/adminer": () =>
        json({
          url: "https://adminer.example.com/?racksail-ticket=abc",
          username: "acme_shop",
          expiresAt: "2026-10-18T09:32:00Z",
        }),
    });
    renderPart(Connect, { kind: "databases.database", resource: db } as ResourceContext, api);
    expect(
      await screen.findByText("This database is close to its quota; past it, writes are locked."),
    ).toBeInTheDocument();
    expect(await screen.findByText("/run/racksail-db/main/mysqld.sock")).toBeInTheDocument();
    expect(screen.getByText("3306")).toBeInTheDocument();
    const users = screen.getByRole("region", { name: "Users" });
    expect(await within(users).findByRole("link", { name: "acme_shop" })).toHaveAttribute(
      "href",
      "/databases/users/dbuser_01",
    );
    expect(within(users).getByText("All access")).toBeInTheDocument();

    await userEvent.click(screen.getByRole("button", { name: "Open in Adminer" }));
    await waitFor(() =>
      expect(tab.location.href).toBe("https://adminer.example.com/?racksail-ticket=abc"),
    );
    expect(tab.opener).toBeNull();
    expect(tab.close).not.toHaveBeenCalled();
  });

  it("opens the database in an Adminer without a name at its port, where the panel is open", async () => {
    const tab = { opener: {} as unknown, location: { href: "" }, close: vi.fn() };
    vi.spyOn(window, "open").mockReturnValue(tab as unknown as Window);
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds }),
      "GET /api/v1/databases/servers/dbserver_01": () => json(mariadb),
      "GET /api/v1/databases/users": () => json({ items: [user] }),
      "POST /api/v1/databases/databases/db_01/adminer": () =>
        json({
          port: 62000,
          path: "/?racksail-ticket=abc",
          username: "acme_shop",
          expiresAt: "2026-10-18T09:32:00Z",
        }),
    });
    renderPart(Connect, { kind: "databases.database", resource: db } as ResourceContext, api);
    await userEvent.click(await screen.findByRole("button", { name: "Open in Adminer" }));
    await waitFor(() =>
      expect(tab.location.href).toBe("https://localhost:62000/?racksail-ticket=abc"),
    );
    expect(tab.close).not.toHaveBeenCalled();
  });

  it("closes the tab it opened when Adminer can't open the database", async () => {
    const tab = { opener: {} as unknown, location: { href: "" }, close: vi.fn() };
    vi.spyOn(window, "open").mockReturnValue(tab as unknown as Window);
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds }),
      "GET /api/v1/databases/servers/dbserver_01": () => json(mariadb),
      "GET /api/v1/databases/users": () => json({ items: [] }),
      "POST /api/v1/databases/databases/db_01/adminer": () =>
        json(
          {
            type: "about:blank",
            status: 409,
            code: "databases.adminer_not_ready",
            detail: "Adminer isn't ready yet. Set it up, or wait for it to finish starting.",
          },
          409,
        ),
    });
    renderPart(Connect, { kind: "databases.database", resource: db } as ResourceContext, api);
    await userEvent.click(await screen.findByRole("button", { name: "Open in Adminer" }));
    await waitFor(() => expect(tab.close).toHaveBeenCalled());
    expect(tab.location.href).toBe("");
  });

  it("previews a copy of the database", async () => {
    let body: unknown;
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds }),
      "GET /api/v1/databases/servers/dbserver_01": () => json(mariadb),
      "GET /api/v1/databases/users": () => json({ items: [] }),
      "POST /api/v1/databases/databases/db_01/clone": async (request) => {
        body = await request.json();
        return json(changeSet({ title: "Copy acme_shop" }));
      },
    });
    renderPart(Connect, { kind: "databases.database", resource: db } as ResourceContext, api);
    const name = await screen.findByRole("textbox", { name: "The copy's name" });
    expect(name).toHaveValue("acme_shop_copy");
    await userEvent.clear(name);
    await userEvent.type(name, "acme_shop_staging");
    await userEvent.click(screen.getByRole("button", { name: "Preview the copy" }));
    await waitFor(() => expect(body).toEqual({ name: "acme_shop_staging", copyGrants: true }));
  });
});

describe("a server's Connect tab", () => {
  const valkey = (
    id: string,
    level: "server" | "account",
    spec: Record<string, unknown>,
    socket: string,
  ) =>
    resource(
      id,
      { name: id, engine: "valkey", version: "8.1", ...spec },
      { phase: "ready", running: true, socket, ...(spec.port ? { port: spec.port } : {}) },
      { scope: { level, id: level === "account" ? "acct_01" : "" } } as Partial<Resource>,
    );

  it("says a shared cache's clients sign in with the password Racksail made", async () => {
    renderPart(ServerConnect, {
      kind: "databases.server",
      resource: valkey("kv", "server", { port: 6379 }, "/run/racksail-db/kv/valkey.sock"),
    } as ResourceContext);
    expect(await screen.findByText("6379")).toBeInTheDocument();
    expect(screen.getByText("/run/racksail-db/kv/valkey.sock")).toBeInTheDocument();
    expect(screen.getByText(/a password Racksail made/)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Set a password" })).toHaveAttribute(
      "href",
      "/databases/servers/kv/edit",
    );
  });

  it("says a site's cache on its socket takes no password", async () => {
    renderPart(ServerConnect, {
      kind: "databases.server",
      resource: valkey("cache-0a1b", "account", {}, "/run/racksail-db/cache-0a1b/valkey.sock"),
    } as ResourceContext);
    expect(await screen.findByText(/Only the account's own processes/)).toBeInTheDocument();
    expect(screen.queryByText("Port")).not.toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "Set a password" })).not.toBeInTheDocument();
  });

  it("warns that a shared Memcached server is open to the machine", async () => {
    renderPart(ServerConnect, {
      kind: "databases.server",
      resource: resource(
        "memo",
        { name: "memo", engine: "memcached", version: "1.6", port: 11211 },
        { phase: "ready", port: 11211 },
      ),
    } as ResourceContext);
    expect(await screen.findByText(/every process on this machine can reach/)).toBeInTheDocument();
  });

  it("sends people to the users of an SQL server", async () => {
    renderPart(ServerConnect, { kind: "databases.server", resource: mariadb } as ResourceContext);
    expect(await screen.findByText(/as the server's users/)).toBeInTheDocument();
    expect(screen.getByText("/run/racksail-db/main/mysqld.sock")).toBeInTheDocument();
  });
});

describe("a user's Password tab", () => {
  it("takes a typed password of at least twelve characters and sends it to apply", async () => {
    const sent: { query: string; body: unknown }[] = [];
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds }),
      "POST /api/v1/databases/users/dbuser_01/rotate-password": async (request) => {
        sent.push({ query: new URL(request.url).search, body: await request.json() });
        return json(changeSet({ title: "Rotate the password of acme_shop" }));
      },
    });
    const user = resource(
      "dbuser_01",
      { username: "acme_shop", server: "dbserver_01" },
      { phase: "ready", rotatedAt: "2026-10-10T09:00:00Z", hosts: ["localhost", "127.0.0.1"] },
      { kind: "databases.user" },
    );
    renderPart(Password, { kind: "databases.user", resource: user } as ResourceContext, api);
    expect(await screen.findByText(/The password last changed/)).toBeInTheDocument();
    // A password the panel made would reach nobody for a user of the
    // person's own, so typing one comes first.
    expect(screen.getByRole("radio", { name: "Type one" })).toBeChecked();
    const field = screen.getByLabelText("New password");
    await userEvent.type(field, "too short");
    expect(screen.getByText("Use at least 12 characters.")).toBeInTheDocument();
    // Sent as it is, it says what needs attention and goes there instead.
    await userEvent.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(screen.getByText("One field needs attention.")).toBeInTheDocument();
    expect(field).toHaveFocus();
    expect(sent).toHaveLength(0);
    await userEvent.type(field, " but now long enough");
    await userEvent.click(screen.getByRole("button", { name: "Preview the change" }));
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]?.query).toContain("dryRun=true");
    expect(sent[0]?.body).toEqual({ password: "too short but now long enough" });
  });

  it("makes a strong password for a user a site's configuration gets", async () => {
    const user = resource(
      "dbuser_02",
      { username: "acme_wp", server: "dbserver_01" },
      { phase: "ready" },
      { kind: "databases.user", labels: { [ownerLabel]: "site_01" } },
    );
    renderPart(Password, { kind: "databases.user", resource: user } as ResourceContext);
    expect(await screen.findByText(/picks the new password up by itself/)).toBeInTheDocument();
    expect(screen.getByRole("radio", { name: "Make a strong one" })).toBeChecked();
  });
});

describe("the module's first screen", () => {
  it("shows its servers, what needs attention and Adminer", async () => {
    const locked = resource(
      "db_02",
      { name: "acme_blog", server: "dbserver_01" },
      { phase: "ready", quotaPercent: 104, writeLocked: true },
      { kind: "databases.database" },
    );
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds }),
      "GET /api/v1/databases/engines": () => json({ engines }),
      "GET /api/v1/databases/servers": () => json({ items: [mariadb] }),
      "GET /api/v1/databases/databases": () => json({ items: [locked] }),
      "GET /api/v1/databases/adminer": () => json({ items: [] }),
    });
    renderPart(DatabasesOverview, {}, api);
    expect(await screen.findByRole("link", { name: "main" })).toHaveAttribute(
      "href",
      "/databases/servers/dbserver_01",
    );
    expect(screen.getByText("MariaDB 11.8")).toBeInTheDocument();
    expect(screen.getByText("Running")).toBeInTheDocument();
    expect(screen.getByText("An index is suggested.")).toBeInTheDocument();
    expect(
      await screen.findByText("acme_blog is over its quota, so writes to it are locked."),
    ).toBeInTheDocument();
    expect(await screen.findByText("Adminer isn't set up")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Set up Adminer" })).toBeInTheDocument();
    expect(screen.getByText("11.8 (default), installed")).toBeInTheDocument();
    expect(screen.getByText("11.4, amd64 servers only")).toBeInTheDocument();
    // Percona builds no archives for arm64.
    expect(screen.getByText("8.4 (default), amd64 servers only")).toBeInTheDocument();
    expect(screen.getByText("8.0, amd64 servers only")).toBeInTheDocument();
    expect(screen.getByText("11.4 and 10.11 come from the vendor's archives.")).toBeInTheDocument();
  });
});

describe("the module's home card", () => {
  it("sums the databases up and reads them again when one changes", async () => {
    let locked = false;
    const api = fakeApi({
      "GET /api/v1/databases/servers": () =>
        json({
          items: [
            {
              ...mariadb,
              status: { ...(mariadb.status as Record<string, unknown>), sizeBytes: 2_000_000 },
            },
          ],
        }),
      "GET /api/v1/databases/databases": () =>
        json({
          items: [
            resource(
              "db_01",
              { name: "acme_shop", server: "dbserver_01" },
              { phase: "ready", writeLocked: locked },
              { kind: "databases.database" },
            ),
          ],
        }),
    });
    const { live, sources } = fakeLive();
    renderPart(DatabasesCard, {}, api, messages, live);
    expect(await screen.findByText("1 database on 1 server, taking 2 MB.")).toBeInTheDocument();
    expect(screen.getByText(/Every server is running/)).toBeInTheDocument();
    locked = true;
    const stream = sources.find((source) => source.url.startsWith("/api/v1/resources/stream"));
    expect(stream?.url).toBe("/api/v1/resources/stream");
    act(() => {
      stream?.open();
      stream?.emit("notice", { op: "updated", id: "db_01", kind: "databases.database" });
    });
    expect(await screen.findByText("A database is over its quota and locked.")).toBeInTheDocument();
  });
});

describe("a new database", () => {
  it("offers the servers the account may use and previews the database", async () => {
    let sent: { query: string; body: unknown } | undefined;
    const api = fakeApi({
      "GET /api/v1/kinds": () =>
        json({ kinds: [...kinds, kind("core.account", "accounts", "acct", "/api/v1/accounts")] }),
      "GET /api/v1/accounts": () =>
        json({
          items: [
            resource(
              "acct_01",
              { name: "Acme", slug: "acme" },
              {},
              {
                kind: "core.account",
                scope: { level: "account", id: "acct_01" },
              },
            ),
          ],
        }),
      "GET /api/v1/databases/placements": (request) => {
        expect(new URL(request.url).searchParams.get("account")).toBe("acct_01");
        return json({
          servers: [
            {
              id: "dbserver_01",
              name: "main",
              engine: "mariadb",
              version: "11.8",
              shared: true,
              default: true,
            },
            {
              id: "dbserver_02",
              name: "reports",
              engine: "postgresql",
              version: "17",
              shared: true,
            },
          ],
        });
      },
      "POST /api/v1/databases/databases": async (request) => {
        sent = { query: new URL(request.url).search, body: await request.json() };
        return json(changeSet({ title: "Create acme_shop" }));
      },
    });
    renderPart(NewDatabase, {}, api);
    const server = await screen.findByRole("combobox", { name: "Server" });
    expect(server).toHaveTextContent("main");
    const name = screen.getByRole("textbox", { name: "Name" });
    const create = screen.getByRole("button", { name: "Create database" });
    await userEvent.type(name, "shop");
    expect(
      await screen.findAllByText("On a shared server, names start with acme_."),
    ).not.toHaveLength(0);
    expect(create).toBeDisabled();
    await userEvent.clear(name);
    await userEvent.type(name, "acme_shop");
    await userEvent.click(create);
    await waitFor(() => expect(sent).toBeDefined());
    expect(sent?.query).toContain("dryRun=true");
    expect(sent?.body).toMatchObject({
      spec: { server: "dbserver_01", name: "acme_shop" },
      scope: { level: "account", id: "acct_01" },
    });
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
  });

  it("leads to opening an account first, while there's none", async () => {
    const api = fakeApi({
      "GET /api/v1/kinds": () =>
        json({ kinds: [...kinds, kind("core.account", "accounts", "acct", "/api/v1/accounts")] }),
      "GET /api/v1/accounts": () => json({ items: [] }),
    });
    // With hosting on, an account opens on a plan, with its hosting.
    for (const [states, href] of [
      [{ databases: "on" }, "/accounts?new=1"],
      [{ databases: "on", hosting: "on" }, "/hosting/open"],
    ] as const) {
      const view = renderPart(
        () => (
          <ModulesProvider modules={[]} states={states}>
            <NewDatabase />
          </ModulesProvider>
        ),
        {},
        api,
      );
      expect(
        await screen.findByRole("heading", { level: 2, name: "Open an account first" }),
      ).toBeInTheDocument();
      expect(screen.getByRole("link", { name: "Open an account" })).toHaveAttribute("href", href);
      expect(screen.queryByRole("button", { name: "Create database" })).not.toBeInTheDocument();
      view.unmount();
    }
  });
});
