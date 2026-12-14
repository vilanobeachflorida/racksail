import { parse } from "@formatjs/icu-messageformat-parser";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import type { Kind } from "@/app/screens/resources/kinds";
import { shellMessages } from "@/lib/i18n";
import type { LiveClient } from "@/lib/live";
import { createQueryClient } from "@/lib/query";
import { fakeApi, fakeLive, json, renderShell } from "@/test/render";
import { accountKind, changeSet } from "@/test/resources";
import web from "./index";
import messagesEntry from "./messages/en.json";
import messagesRest from "./messages/rest/en.json";
import screenMessages from "./screens/messages/en.json";
import { splitArgs } from "./screens/tools";

const messages = { ...messagesEntry, ...messagesRest };

type Route = (request: Request) => Response | Promise<Response>;

const siteKind = {
  name: "web.site",
  module: "web",
  title: "Site",
  plural: "sites",
  prefix: "site",
  scope: "account",
  path: "/api/v1/web/sites",
  description: "A website.",
  risks: { create: "low", update: "medium", delete: "high" },
  actions: [
    { name: "deploy", title: "Deploy", summary: "Deploy a new release", risk: "medium" },
    { name: "rollback", title: "Roll back", summary: "Go back to a release", risk: "medium" },
    { name: "run", title: "Run a tool", summary: "Run a tool", risk: "medium", hasInput: true },
  ],
  indexes: [],
  events: [],
  backup: { covered: true },
  ui: { titleField: "name" },
  spec: { type: "object", properties: { name: { type: "string" } } },
  status: { type: "object", properties: { phase: { type: "string" } } },
  inputs: {},
  outputs: {},
} as unknown as Kind;

const previewKind = {
  ...siteKind,
  name: "web.preview",
  title: "Preview",
  plural: "previews",
  prefix: "prev",
  path: "/api/v1/web/previews",
  actions: [{ name: "deploy", title: "Redeploy", summary: "Deploy the branch again", risk: "low" }],
} as unknown as Kind;

const shop = {
  id: "site_01k70000000000000000000001",
  kind: "web.site",
  scope: { level: "account", id: "acct_01k70000000000000000000001" },
  generation: 2,
  revision: 3,
  createdAt: "2026-10-01T10:00:00Z",
  updatedAt: "2026-10-10T10:00:00Z",
  spec: {
    name: "shop",
    domains: [{ name: "shop.example.com" }],
    stack: "node",
    source: { type: "git", git: { url: "https://git.example.com/acme/shop.git" } },
    previews: { enabled: true },
  },
  status: {
    phase: "ready",
    observedGeneration: 2,
    url: "https://shop-acme.web1.racksail.com",
    release: "r2",
    releases: [
      {
        id: "r1",
        source: "git",
        ref: "main",
        message: "First",
        ready: true,
        createdAt: "2026-10-01T10:00:00Z",
      },
      {
        id: "r2",
        source: "git",
        ref: "main",
        message: "Second",
        ready: true,
        live: true,
        createdAt: "2026-10-02T10:00:00Z",
      },
    ],
    domains: [{ name: "shop.example.com", verified: true, method: "dns", pointing: true }],
    runtime: { name: "node", version: "24", patch: "24.22.0" },
  },
};

const blog = {
  ...shop,
  id: "site_01k70000000000000000000002",
  spec: {
    name: "blog",
    domains: [{ name: "blog.example.com" }, { name: "www.blog.example.org" }],
    stack: "php",
    framework: "wordpress",
    source: { type: "direct" },
  },
  status: {
    phase: "ready",
    url: "https://blog-acme.web1.racksail.com",
    framework: "wordpress",
    units: [
      "racksail-site-acme-blog.service",
      "racksail-site-acme-blog.socket",
      "racksail-site-acme-blog-job-cron.service",
      "racksail-site-acme-blog-job-cron.timer",
    ],
    domains: [
      {
        name: "blog.example.com",
        verified: true,
        method: "zone",
        pointing: true,
        checkedAt: "2026-10-10T10:00:00Z",
      },
      {
        name: "www.blog.example.org",
        token: "racksail-verification=0123456789abcdef0123456789abcdef",
      },
    ],
  },
};

const preview = {
  id: "prev_01k70000000000000000000001",
  kind: "web.preview",
  scope: shop.scope,
  revision: 1,
  createdAt: "2026-10-09T10:00:00Z",
  spec: { site: shop.id, branch: "feature/checkout", commit: "4f1c2d3e4f5a" },
  status: {
    phase: "ready",
    url: "https://checkout-a1b2c3--shop-acme.web1.racksail.com",
    commit: "4f1c2d3e4f5a",
    deployed: "2026-10-10T10:00:00Z",
  },
};

function usage(at: string, cpuTime: number, requests: number) {
  return {
    at,
    memoryBytes: 96 << 20,
    cpuTime,
    requests,
    diskBytes: 5 << 20,
    running: 1,
    sleeping: 1,
    tasks: 4,
    units: 2,
    memoryLimitBytes: 512 << 20,
  };
}

function panel(routes: Record<string, Route> = {}) {
  const sent: { method: string; path: string; search: string; body: unknown }[] = [];
  const all: Record<string, Route> = {
    "GET /api/v1/kinds": () => json({ kinds: [siteKind, accountKind, previewKind] }),
    "GET /api/v1/kinds/web.site": () =>
      json({
        ...siteKind,
        inputs: {
          run: {
            type: "object",
            properties: { tool: { type: "string" }, args: { type: "array" } },
          },
        },
      }),
    "GET /api/v1/web/sites": () => json({ items: [shop, blog] }),
    [`GET /api/v1/web/sites/${shop.id}`]: () => json(shop),
    [`GET /api/v1/web/sites/${blog.id}`]: () => json(blog),
    [`GET /api/v1/web/sites/${shop.id}/usage`]: () => json(usage("2026-10-19T10:00:00Z", 0, 1200)),
    [`GET /api/v1/web/sites/${blog.id}/usage`]: () => json(usage("2026-10-19T10:00:00Z", 0, 10)),
    "GET /api/v1/web/previews": () => json({ items: [preview] }),
    "GET /api/v1/web/runtime-lines": () =>
      json({
        runtimes: [
          {
            name: "node",
            title: "Node.js",
            source: "archive",
            lines: [{ version: "24", default: true }, { version: "22" }],
          },
        ],
        stacks: [{ stack: "node", runtime: "node" }, { stack: "static" }],
      }),
    "GET /api/v1/web/presets": () =>
      json({ presets: [{ id: "nextjs", title: "Next.js", stack: "node", runtime: "node" }] }),
    "GET /api/v1/core/accounts": () =>
      json({
        items: [
          { id: "acct_01k70000000000000000000001", kind: "core.account", spec: { name: "Acme" } },
        ],
      }),
    ...routes,
  };
  const recorded: Record<string, Route> = {};
  for (const [key, route] of Object.entries(all)) {
    recorded[key] = async (request) => {
      const url = new URL(request.url);
      const text = request.method === "GET" ? "" : await request.clone().text();
      sent.push({
        method: request.method,
        path: url.pathname,
        search: url.search,
        body: text ? JSON.parse(text) : undefined,
      });
      return route(request);
    };
  }
  return { api: fakeApi(recorded), sent };
}

function show(path: string, routes: Record<string, Route> = {}, live?: LiveClient) {
  const p = panel(routes);
  renderShell({
    modules: [web],
    messages: { ...shellMessages, ...messages },
    path,
    api: p.api,
    ...(live ? { live } : {}),
  });
  return p;
}

describe("the web module's screens", () => {
  it("list the sites with the way to add one", async () => {
    show("/web");
    expect(await screen.findByText("shop")).toBeInTheDocument();
    expect(screen.getByText("shop.example.com")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /Add a site/ })).toHaveAttribute(
      "href",
      "/web/sites/new",
    );
  });

  it("say how the builder's build of a site's runtime is doing", async () => {
    const built = (active: string, build: string) => ({
      ...shop,
      status: {
        ...shop.status,
        runtime: {
          name: "node",
          version: "24",
          patch: "24.11.1",
          recipe: "brcp_01k70000000000000000000001",
          build,
          active,
        },
      },
    });
    for (const [active, build, words] of [
      [
        "",
        "aa".repeat(32),
        "The builder is making its first build; the site starts once it is in place",
      ],
      ["aa".repeat(32), "bb".repeat(32), /Runs on its build from before the latest change/],
      ["bb".repeat(32), "bb".repeat(32), "Built by the builder"],
    ] as const) {
      const { unmount } = renderShell({
        modules: [web],
        messages: { ...shellMessages, ...messages },
        path: `/web/sites/${shop.id}`,
        api: panel({ [`GET /api/v1/web/sites/${shop.id}`]: () => json(built(active, build)) }).api,
      });
      expect(await screen.findByText(words)).toBeInTheDocument();
      unmount();
    }
  });

  it("name a site's runtime, with its patch once it's installed", async () => {
    for (const [runtime, words] of [
      [{ name: "node", version: "24", patch: "24.22.0" }, "Node.js 24 (24.22.0)"],
      [{ name: "php", version: "8.4" }, "PHP 8.4"],
    ] as const) {
      const { unmount } = renderShell({
        modules: [web],
        messages: { ...shellMessages, ...messages },
        path: `/web/sites/${shop.id}`,
        api: panel({
          [`GET /api/v1/web/sites/${shop.id}`]: () =>
            json({ ...shop, status: { ...shop.status, runtime } }),
        }).api,
      });
      expect(await screen.findByText(words)).toBeInTheDocument();
      unmount();
    }
  });

  it("say what to do when there are no sites", async () => {
    show("/web", { "GET /api/v1/web/sites": () => json({ items: [] }) });
    expect(await screen.findByText("No sites yet")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /Add a site/ })).toBeInTheDocument();
  });

  it("show a site's releases and go back to one through the preview", async () => {
    const { sent } = show(`/web/sites/${shop.id}/deploys`, {
      [`POST /api/v1/web/sites/${shop.id}/actions/rollback`]: () =>
        json(changeSet({ id: "chg_rollback", title: "Roll back shop" })),
    });
    expect(await screen.findByText("Second")).toBeInTheDocument();
    expect(screen.getByText("Live")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: /Go back to this/ }));
    await waitFor(() =>
      expect(
        sent.some((r) => r.path.endsWith("/actions/rollback") && r.search.includes("dryRun=true")),
      ).toBe(true),
    );
    const request = sent.find((r) => r.path.endsWith("/actions/rollback"));
    expect(request?.body).toEqual({ release: "r1" });
  });

  it("show the release a rollback made live while a tab's page opened its stream again", async () => {
    const { live, sources } = fakeLive();
    let current = shop;
    // The app keeps what it loaded for a while rather than load it again
    // for every page that shows it.
    renderShell({
      modules: [web],
      messages: { ...shellMessages, ...messages },
      path: `/web/sites/${shop.id}/deploys`,
      api: panel({ [`GET /api/v1/web/sites/${shop.id}`]: () => json(current) }).api,
      live,
      queryClient: createQueryClient(),
    });
    expect(await screen.findByText("Second")).toBeInTheDocument();
    const streams = () => sources.filter((s) => s.url === "/api/v1/resources/stream");
    await waitFor(() => expect(streams()).toHaveLength(1));
    act(() => streams()[0]?.open());
    // The rollback is applied; its notice is sent while the overview's own
    // page takes the deploys page's place and opens the stream again.
    current = {
      ...shop,
      status: {
        ...shop.status,
        release: "r1",
        releases: shop.status.releases.map((r) => ({ ...r, live: r.id === "r1" })),
      },
    };
    await userEvent.click(screen.getByRole("tab", { name: "Overview" }));
    const release = (await screen.findByText("Live release")).nextElementSibling;
    expect(release).toHaveTextContent("r2");
    await waitFor(() => expect(streams()).toHaveLength(2));
    act(() => streams()[1]?.open());
    await waitFor(() => expect(release).toHaveTextContent("r1"));
  });

  it("add a site from a repository, previewing the change", async () => {
    const { sent } = show("/web/sites/new", {
      "POST /api/v1/web/sites": () => json(changeSet({ id: "chg_new", title: "Create site" })),
    });
    await userEvent.click(await screen.findByRole("button", { name: /Continue/ }));
    await userEvent.type(screen.getByRole("textbox", { name: /Domain/ }), "blog.example.com");
    await userEvent.type(
      screen.getByRole("textbox", { name: /Repository/ }),
      "https://git.example.com/acme/blog.git",
    );
    await userEvent.click(screen.getByRole("button", { name: "Preview the change" }));
    await waitFor(() =>
      expect(sent.some((r) => r.method === "POST" && r.path === "/api/v1/web/sites")).toBe(true),
    );
    const request = sent.find((r) => r.method === "POST" && r.path === "/api/v1/web/sites");
    expect(request?.search).toContain("dryRun=true");
    expect(request?.body).toMatchObject({
      scope: { level: "account", id: "acct_01k70000000000000000000001" },
      spec: {
        name: "blog",
        domains: [{ name: "blog.example.com" }],
        source: { type: "git", git: { url: "https://git.example.com/acme/blog.git" } },
      },
    });
  });

  it("lead to opening an account with its hosting before a site, while hosting is on", async () => {
    renderShell({
      modules: [web],
      messages: { ...shellMessages, ...messages },
      path: "/web/sites/new",
      api: panel({ "GET /api/v1/core/accounts": () => json({ items: [] }) }).api,
      states: { web: "on", hosting: "on" },
    });
    expect(await screen.findByRole("link", { name: "Open an account" })).toHaveAttribute(
      "href",
      "/hosting/open",
    );
  });

  it("lead to opening an account before a site, while there's none", async () => {
    const user = userEvent.setup();
    renderShell({
      modules: [web],
      messages: { ...shellMessages, ...messages },
      path: "/web/sites/new",
      api: panel({ "GET /api/v1/core/accounts": () => json({ items: [] }) }).api,
      states: { web: "on" },
    });
    expect(
      await screen.findByRole("heading", { level: 2, name: "Open an account first" }),
    ).toBeInTheDocument();
    const open = screen.getByRole("link", { name: "Open an account" });
    expect(open).toHaveAttribute("href", "/accounts?new=1");
    expect(screen.queryByRole("button", { name: /Continue/ })).not.toBeInTheDocument();

    // The accounts' form opens with focus in its first field, and nothing
    // to fix shows before anything is typed or sent.
    await user.click(open);
    const dialog = await screen.findByRole("dialog", { name: "Open an account" });
    expect(await screen.findByText("Accounts · Racksail")).toHaveAttribute("aria-live", "polite");
    // The account's name comes first, before its owner's.
    const [name] = within(dialog).getAllByRole("textbox", { name: "Name" });
    expect(name).toHaveFocus();
    expect(name).not.toHaveAttribute("aria-invalid");
    expect(within(dialog).queryByRole("alert")).not.toBeInTheDocument();
  });

  it("check a new site's fields, say how many need attention and go to the first", async () => {
    const { sent } = show("/web/sites/new", {
      "GET /api/v1/core/accounts": () =>
        json({
          items: [
            { id: "acct_01k70000000000000000000001", kind: "core.account", spec: { name: "Acme" } },
            { id: "acct_01k70000000000000000000002", kind: "core.account", spec: { name: "Beta" } },
          ],
        }),
    });
    await userEvent.click(await screen.findByRole("button", { name: /Continue/ }));
    const domain = screen.getByRole("textbox", { name: /Domain/ });
    await userEvent.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(await screen.findByText("4 fields need attention.")).toBeInTheDocument();
    expect(screen.getByText("Choose the account the site belongs to.")).toBeInTheDocument();
    expect(domain).toHaveFocus();
    expect(domain).toHaveAttribute("aria-invalid", "true");
    expect(sent.some((r) => r.method === "POST")).toBe(false);

    await userEvent.type(domain, "blog.example.com");
    expect(await screen.findByText("2 fields need attention.")).toBeInTheDocument();
    expect(domain).not.toHaveAttribute("aria-invalid");
  });

  it("follow what a site uses over its stream", async () => {
    const { live, sources } = fakeLive();
    show(`/web/sites/${shop.id}`, {}, live);
    expect(await screen.findByText("96 MiB")).toBeInTheDocument();
    expect(screen.getByText("of 512 MiB")).toBeInTheDocument();
    const stream = await waitFor(() => {
      const found = sources.find((s) => s.url.endsWith(`/sites/${shop.id}/usage/stream`));
      expect(found).toBeDefined();
      return found;
    });
    act(() => {
      stream?.open();
      stream?.emit("usage", usage("2026-10-19T10:00:05Z", 0, 1200));
      // Half a second of CPU and 60 requests over five seconds.
      stream?.emit("usage", usage("2026-10-19T10:00:10Z", 500_000_000, 1260));
    });
    expect(await screen.findByText("10%")).toBeInTheDocument();
    expect(screen.getByText("720 a minute")).toBeInTheDocument();
  });

  it("list a site's scheduled jobs and run one through the preview", async () => {
    const { sent } = show(`/web/sites/${blog.id}`, {
      [`POST /api/v1/web/sites/${blog.id}/actions/run_schedule`]: () =>
        json(changeSet({ id: "chg_job", title: "Run cron" })),
    });
    await userEvent.click(await screen.findByRole("button", { name: /Run cron now/ }));
    await waitFor(() =>
      expect(sent.some((r) => r.path.endsWith("/actions/run_schedule"))).toBe(true),
    );
    const request = sent.find((r) => r.path.endsWith("/actions/run_schedule"));
    expect(request?.search).toContain("dryRun=true");
    expect(request?.body).toEqual({ name: "cron" });
  });

  it("show a site's previews and redeploy one", async () => {
    const { sent } = show(`/web/sites/${shop.id}/deploys`, {
      [`POST /api/v1/web/previews/${preview.id}/actions/deploy`]: () =>
        json(changeSet({ id: "chg_preview", title: "Redeploy feature/checkout" })),
    });
    expect(await screen.findByText("feature/checkout")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /Open/ })).toHaveAttribute("href", preview.status.url);
    await userEvent.click(screen.getByRole("button", { name: /Redeploy/ }));
    await waitFor(() =>
      expect(
        sent.some(
          (r) =>
            r.path === `/api/v1/web/previews/${preview.id}/actions/deploy` &&
            r.search.includes("dryRun=true"),
        ),
      ).toBe(true),
    );
    const list = sent.find((r) => r.path === "/api/v1/web/previews");
    expect(list?.search).toContain(`site=${shop.id}`);
  });

  it("run a tool in a site's sandbox through the preview", async () => {
    const { sent } = show(`/web/sites/${blog.id}`, {
      [`POST /api/v1/web/sites/${blog.id}/actions/run`]: () =>
        json(changeSet({ id: "chg_run", title: "Run WP-CLI" })),
    });
    await userEvent.click(await screen.findByRole("button", { name: /More actions/ }));
    await userEvent.click(await screen.findByRole("menuitem", { name: /Run a tool/ }));
    const dialog = await screen.findByRole("dialog");
    await userEvent.type(
      within(dialog).getByRole("textbox", { name: /Arguments/ }),
      'option get "blog name"',
    );
    await userEvent.click(within(dialog).getByRole("button", { name: "Preview the change" }));
    await waitFor(() => expect(sent.some((r) => r.path.endsWith("/actions/run"))).toBe(true));
    const request = sent.find((r) => r.path.endsWith("/actions/run"));
    expect(request?.search).toContain("dryRun=true");
    expect(request?.body).toEqual({ tool: "wp", args: ["option", "get", "blog name"] });
  });

  it("make another domain the main one, and say how to verify one", async () => {
    const { sent } = show(`/web/sites/${blog.id}/domains`, {
      [`PUT /api/v1/web/sites/${blog.id}`]: () =>
        json(changeSet({ id: "chg_domains", title: "Change blog" })),
    });
    await userEvent.click(await screen.findByRole("button", { name: /How to verify it/ }));
    expect(screen.getByText("_racksail-verification.www.blog.example.org")).toBeInTheDocument();
    // A certificate of one's own is uploaded rather than obtained.
    expect(screen.getByRole("link", { name: "Upload a certificate" })).toHaveAttribute(
      "href",
      "/web/certificates/new",
    );
    expect(
      screen.getByText(
        "http://www.blog.example.org/.well-known/racksail-verification/0123456789abcdef0123456789abcdef",
      ),
    ).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: /More for www.blog.example.org/ }));
    await userEvent.click(await screen.findByRole("menuitem", { name: /Make it the main domain/ }));
    await waitFor(() => expect(sent.some((r) => r.method === "PUT")).toBe(true));
    const request = sent.find((r) => r.method === "PUT");
    expect(request?.body).toMatchObject({
      spec: {
        domains: [{ name: "www.blog.example.org", redirect: false }, { name: "blog.example.com" }],
      },
    });
  });

  it("say which records the zone keeps, what keeps one out, and where checked domains point", async () => {
    const record = (name: string, type: string, value: string) => ({ name, type, value });
    show(`/web/sites/${blog.id}/domains`, {
      [`GET /api/v1/web/sites/${blog.id}/dns`]: () =>
        json({
          addresses: ["203.0.113.10"],
          zones: ["blog.example.com"],
          records: [
            {
              ...record("blog.example.com", "A", "203.0.113.10"),
              hosted: true,
              found: true,
              purpose: "address",
            },
            {
              ...record("www.blog.example.com", "A", "203.0.113.10"),
              hosted: false,
              conflicts: [record("www.blog.example.com", "CNAME", "shops.example.net")],
              found: false,
              purpose: "address",
            },
            {
              ...record("www.blog.example.org", "A", "203.0.113.10"),
              hosted: false,
              found: true,
              purpose: "address",
            },
            {
              ...record(
                "_racksail-verification.www.blog.example.org",
                "TXT",
                "racksail-verification=0123456789abcdef0123456789abcdef",
              ),
              hosted: false,
              found: false,
              purpose: "verification",
            },
          ],
        }),
    });
    // Only the domain that was checked says where it points.
    expect(await screen.findByText("Points here")).toBeInTheDocument();
    expect(screen.queryByText("Doesn't point here")).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Look them up" }));
    expect(await screen.findByText("Kept here")).toBeInTheDocument();
    expect(screen.getByText("Kept out")).toBeInTheDocument();
    expect(
      screen.getByText(
        "This server's DNS has CNAME shops.example.net at the name instead. Remove it in the zone to let the record in.",
      ),
    ).toBeInTheDocument();
    expect(screen.getByText("In place")).toBeInTheDocument();
    expect(screen.getByText("Missing")).toBeInTheDocument();
  });

  it("install an app from the catalog with the values its recipe asks for", async () => {
    const item = {
      id: "ghost",
      kind: "app",
      name: "Ghost",
      version: "6.4.0",
      summary: "A publishing platform.",
      licenseClass: "open-source",
      catalog: "cat_01k70000000000000000000001",
      catalogName: "official",
      catalogTitle: "Racksail",
      official: true,
      path: "apps/ghost/recipe.yaml",
      sha256: "0".repeat(64),
      requires: { modules: ["web", "databases"] },
    };
    const { sent } = show("/web/sites/new", {
      "GET /api/v1/catalog/items": (request) =>
        json({
          items: new URL(request.url).searchParams.get("kind") === "app" ? [item] : [],
        }),
      [`GET /api/v1/catalog/items/${item.catalog}/ghost`]: () =>
        json({
          ...item,
          recipe: {
            inputs: [
              { name: "domain", type: "domain", label: "Domain", required: true },
              { name: "adminPassword", type: "password", label: "Admin password", required: true },
            ],
          },
        }),
      "POST /api/v1/catalog/install": () =>
        json(changeSet({ id: "chg_ghost", title: "Install Ghost" })),
    });
    await userEvent.click(await screen.findByRole("button", { name: /An app from the catalog/ }));
    await userEvent.click(screen.getByRole("button", { name: /Continue/ }));
    await userEvent.click(await screen.findByRole("button", { name: /Ghost/ }));
    await userEvent.type(
      await screen.findByRole("textbox", { name: /Domain/ }),
      "news.example.com",
    );
    await userEvent.type(screen.getByLabelText(/Admin password/), "correct horse battery");
    await userEvent.click(screen.getByRole("button", { name: "Preview the change" }));
    await waitFor(() => expect(sent.some((r) => r.path === "/api/v1/catalog/install")).toBe(true));
    const request = sent.find((r) => r.path === "/api/v1/catalog/install");
    expect(request?.search).toContain("dryRun=true");
    expect(request?.body).toEqual({
      catalog: item.catalog,
      item: "ghost",
      scope: { level: "account", id: "acct_01k70000000000000000000001" },
      inputs: { domain: "news.example.com", adminPassword: "correct horse battery" },
    });
  });

  it("show the ID of a page the edge answered a visit with, and find the visit by it", async () => {
    const visit = (path: string, status: number, page?: string) => ({
      source: "access",
      time: "2026-10-19T10:00:00Z",
      message: "",
      access: {
        time: "2026-10-19T10:00:00Z",
        route: "main",
        host: "shop.example.com",
        method: "GET",
        path,
        status,
        bytes: 512,
        durationMs: 3.2,
        ip: "203.0.113.7",
        ...(page ? { page } : {}),
      },
    });
    const { sent } = show(`/web/sites/${shop.id}/logs`, {
      [`GET /api/v1/web/sites/${shop.id}/logs`]: (request) => {
        const query = new URL(request.url).searchParams;
        if (query.get("source") !== "access") {
          return json({ lines: [{ source: "app", message: "listening on 3000" }] });
        }
        const lines = [visit("/", 200), visit("/missing", 404, "k5x2m7q3za")];
        const grep = query.get("grep");
        return json({
          lines: grep ? lines.filter((l) => l.access.page === grep) : lines,
        });
      },
    });
    const user = userEvent.setup();
    expect(await screen.findByText("listening on 3000")).toBeInTheDocument();
    await user.click(screen.getByRole("combobox", { name: "Log" }));
    await user.click(await screen.findByRole("option", { name: "Visits" }));
    const log = await screen.findByRole("log", { name: "The site's access log" });
    expect(
      await within(log).findByText("GET shop.example.com/missing 404 3.2ms 203.0.113.7 k5x2m7q3za"),
    ).toBeInTheDocument();
    // A visit the site itself answered has no page ID after its address.
    expect(
      within(log).getByText("GET shop.example.com/ 200 3.2ms 203.0.113.7"),
    ).toBeInTheDocument();

    // The ID a visitor quotes finds their visit, in the log as read again.
    await user.type(screen.getByRole("searchbox", { name: "Show lines with" }), "k5x2m7q3za");
    const found = () => within(screen.getByRole("log", { name: "The site's access log" }));
    await waitFor(() =>
      expect(found().queryByText("GET shop.example.com/ 200 3.2ms 203.0.113.7")).toBeNull(),
    );
    expect(
      found().getByText("GET shop.example.com/missing 404 3.2ms 203.0.113.7 k5x2m7q3za"),
    ).toBeInTheDocument();
    const searched = sent.filter((r) => r.path.endsWith("/logs") && r.search.includes("grep="));
    expect(searched.at(-1)?.search).toContain("source=access");
    expect(searched.at(-1)?.search).toContain("grep=k5x2m7q3za");
  });
});

describe("what the web module adds to other screens", () => {
  it("shows an account's sites side by side, within the account's limits", async () => {
    const account = "acct_01k70000000000000000000001";
    const { sent } = show(`/core/accounts/${account}`, {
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
      "GET /api/v1/changesets": () => json({ changeSets: [] }),
      "GET /api/v1/events": () => json({ events: [] }),
      "GET /api/v1/jobs": () => json({ jobs: [] }),
      "GET /api/v1/operations": () => json({ operations: [] }),
      "GET /api/v1/web/usage": () =>
        json({
          at: "2026-10-19T10:00:00Z",
          memoryBytes: 300 << 20,
          cpuTime: 0,
          tasks: 12,
          memoryMax: 1 << 30,
          cpuPercent: 200,
          sites: [
            {
              site: shop.id,
              name: "shop",
              domain: "shop.example.com",
              usage: usage("2026-10-19T10:00:00Z", 0, 1200),
            },
          ],
        }),
    });
    await userEvent.click(await screen.findByRole("tab", { name: "Sites" }));
    expect(await screen.findByRole("link", { name: /shop.example.com/ })).toHaveAttribute(
      "href",
      `/web/sites/${shop.id}`,
    );
    expect(screen.getByText("of 1 GiB")).toBeInTheDocument();
    expect(screen.getByText("200%")).toBeInTheDocument();
    const request = sent.find((r) => r.path === "/api/v1/web/usage");
    expect(request?.search).toContain(`account=${account}`);
  });
});

describe("the web module's settings", () => {
  it("set the password of someone who may open a protected path, through the preview", async () => {
    const { sent } = show(`/web/sites/${blog.id}/settings`, {
      [`PUT /api/v1/web/sites/${blog.id}/passwords`]: () =>
        json(changeSet({ id: "chg_password", title: "Set who may open /staff" })),
    });
    await userEvent.click(await screen.findByRole("button", { name: /^Rules/ }));
    const path = await screen.findByRole("textbox", { name: "Path" });
    await userEvent.clear(path);
    await userEvent.type(path, "/staff");
    await userEvent.type(screen.getByRole("textbox", { name: "Username" }), "jo");
    await userEvent.type(screen.getByLabelText("Password"), "correct horse");
    await userEvent.click(screen.getByRole("button", { name: /Set the password/ }));
    await waitFor(() => expect(sent.some((r) => r.path.endsWith("/passwords"))).toBe(true));
    const request = sent.find((r) => r.path.endsWith("/passwords"));
    expect(request?.search).toContain("dryRun=true");
    expect(request?.body).toEqual({ path: "/staff", username: "jo", password: "correct horse" });
  });
});

describe("the web module's catalogs", () => {
  it("are valid messages, each in one catalog", () => {
    const broken: string[] = [];
    for (const [id, text] of Object.entries({ ...messages, ...screenMessages })) {
      try {
        parse(text, { requiresOtherClause: true });
      } catch (e) {
        broken.push(`${id}: ${(e as Error).message}`);
      }
    }
    expect(broken).toEqual([]);
    expect(Object.keys(screenMessages).filter((id) => id in messages)).toEqual([]);
  });
});

describe("splitting a tool's arguments", () => {
  it("keeps quoted words together and needs no shell", () => {
    expect(splitArgs("plugin list")).toEqual(["plugin", "list"]);
    expect(splitArgs(`search-replace "old site" 'new site' --dry-run`)).toEqual([
      "search-replace",
      "old site",
      "new site",
      "--dry-run",
    ]);
    expect(splitArgs("a\\ b | c")).toEqual(["a b", "|", "c"]);
    expect(splitArgs('""')).toEqual([""]);
    expect(splitArgs("  ")).toEqual([]);
    expect(splitArgs('"open')).toBeUndefined();
  });
});
