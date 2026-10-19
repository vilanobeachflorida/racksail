import { screen, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import type { Kind } from "@/app/screens/resources/kinds";
import { shellMessages } from "@/lib/i18n";
import { fakeApi, json, renderShell } from "@/test/render";
import { accountKind, changeSet } from "@/test/resources";
import web from "./index";
import messages from "./messages/en.json";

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

function panel(routes: Record<string, Route> = {}) {
  const sent: { method: string; path: string; search: string; body: unknown }[] = [];
  const all: Record<string, Route> = {
    "GET /api/v1/kinds": () => json({ kinds: [siteKind, accountKind] }),
    "GET /api/v1/kinds/web.site": () => json(siteKind),
    "GET /api/v1/web/sites": () => json({ items: [shop] }),
    [`GET /api/v1/web/sites/${shop.id}`]: () => json(shop),
    [`GET /api/v1/web/sites/${shop.id}/usage`]: () =>
      json({
        memoryBytes: 64 << 20,
        cpuTime: 0,
        requests: 1200,
        diskBytes: 5 << 20,
        running: 1,
        tasks: 4,
        units: 2,
      }),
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

function show(path: string, routes: Record<string, Route> = {}) {
  const p = panel(routes);
  renderShell({ modules: [web], messages: { ...shellMessages, ...messages }, path, api: p.api });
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
    await userEvent.click(screen.getByRole("button", { name: /Review/ }));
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
});
