import { createMemoryHistory } from "@tanstack/react-router";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, describe, expect, it } from "vitest";
import { shellMessages } from "@/lib/i18n";
import { fakeApi, json, renderApp, renderShell } from "@/test/render";
import { accountKind, changeSet, webhook, webhookKind } from "@/test/resources";
import { specApi } from "@/test/spec-api";
import { recentKey } from "./screens/recent";
import type { Kind } from "./screens/resources/kinds";

afterEach(() => {
  window.localStorage.clear();
  delete document.documentElement.dataset.theme;
  delete document.documentElement.dataset.contrast;
});

type Route = (request: Request) => Response;

function panel(routes: Record<string, Route> = {}) {
  const sent: { method: string; path: string; search: string }[] = [];
  const all: Record<string, Route> = {
    "GET /api/v1/kinds": () => json({ kinds: [webhookKind] }),
    "GET /api/v1/kinds/core.webhook": () => json(webhookKind),
    "GET /api/v1/jobs": () => json({ jobs: [] }),
    "GET /api/v1/events": () => json({ events: [] }),
    "GET /api/v1/core/webhooks": () => json({ items: [webhook()] }),
    "GET /api/v1/core/webhooks/whk_01jq0000000000000000000001": () => json(webhook()),
    "GET /api/v1/operations": () =>
      json({
        operations: [
          {
            id: "listWebhooks",
            method: "GET",
            path: "/api/v1/core/webhooks",
            kind: "core.webhook",
            operation: "list",
            permission: "core.webhook.read",
            risk: "read",
            mutating: false,
            summary: "List webhooks",
          },
          {
            id: "createWebhook",
            method: "POST",
            path: "/api/v1/core/webhooks",
            kind: "core.webhook",
            operation: "create",
            permission: "core.webhook.create",
            risk: "medium",
            mutating: true,
            summary: "Create a webhook",
          },
        ],
      }),
    "GET /api/v1/search": () =>
      json({
        results: [
          {
            id: "whk_01jq0000000000000000000001",
            kind: "core.webhook",
            scope: { level: "server" },
            title: "https://hooks.example.com/racksail",
            phase: "ready",
            updatedAt: "2026-10-14T09:30:00Z",
          },
        ],
      }),
    ...routes,
  };
  const api = fakeApi(
    Object.fromEntries(
      Object.entries(all).map(([key, route]) => [
        key,
        (request: Request) => {
          const url = new URL(request.url);
          sent.push({ method: request.method, path: url.pathname, search: url.search });
          return route(request);
        },
      ]),
    ),
  );
  return { api, sent };
}

async function openBar(user: ReturnType<typeof userEvent.setup>) {
  await user.keyboard("{Control>}k{/Control}");
  return screen.findByRole("dialog", { name: "Command bar" });
}

describe("the command bar", () => {
  it("finds resources of any kind, and leads to every result", async () => {
    const user = userEvent.setup();
    const { api } = panel();
    const { router } = renderShell({ modules: [], messages: shellMessages, api });
    await screen.findByRole("navigation", { name: "Main" });
    const bar = await openBar(user);
    await user.type(within(bar).getByRole("combobox"), "hooks");
    const result = await within(bar).findByRole("option", {
      name: /https:\/\/hooks\.example\.com\/racksail/,
    });
    expect(
      within(bar).getByRole("option", { name: "See every result for “hooks”" }),
    ).toBeInTheDocument();
    await user.click(result);
    await waitFor(() =>
      expect(router.state.location.pathname).toBe("/core/webhooks/whk_01jq0000000000000000000001"),
    );
    const again = await openBar(user);
    await user.type(within(again).getByRole("combobox"), "hooks");
    await user.click(
      await within(again).findByRole("option", { name: "See every result for “hooks”" }),
    );
    await waitFor(() => expect(router.state.location.pathname).toBe("/search"));
    expect(router.state.location.search).toEqual({ q: "hooks" });
  });

  it("searches once typing settles, rather than letter by letter", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel();
    renderShell({ modules: [], messages: shellMessages, api });
    await screen.findByRole("navigation", { name: "Main" });
    const bar = await openBar(user);
    await user.type(within(bar).getByRole("combobox"), "hooks");
    await within(bar).findByRole("option", { name: /https:\/\/hooks\.example\.com\/racksail/ });
    const searched = sent
      .filter((s) => s.path === "/api/v1/search")
      .map((s) => new URLSearchParams(s.search).get("q"));
    expect(searched).toEqual(["hooks"]);
  });

  it("starts new resources and opens the lists of the kinds the person may use", async () => {
    const user = userEvent.setup();
    const { api } = panel();
    const { router } = renderShell({
      modules: [],
      messages: shellMessages,
      api,
      can: (p) => p !== "core.webhook.create",
    });
    await screen.findByRole("navigation", { name: "Main" });
    const bar = await openBar(user);
    expect(await within(bar).findByRole("option", { name: /^Webhooks/ })).toBeInTheDocument();
    expect(within(bar).queryByRole("option", { name: "New webhook" })).not.toBeInTheDocument();
    for (const page of ["All jobs", "Events", "Changes", "Resources", "Search"]) {
      expect(within(bar).getByRole("option", { name: page })).toBeInTheDocument();
    }
    await user.click(within(bar).getByRole("option", { name: /^Webhooks/ }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/core/webhooks"));
  });

  it("opens every settings page of the panel the person may see", async () => {
    const user = userEvent.setup();
    const { api } = panel();
    const { router } = renderShell({ modules: [], messages: shellMessages, api });
    await screen.findByRole("navigation", { name: "Main" });
    const bar = await openBar(user);
    await within(bar).findByRole("option", { name: "Settings" });
    for (const page of [
      "General",
      "Appearance",
      "Theme editor",
      "Notifications",
      "Modules",
      "Rules",
      "Updates",
      "Certificates",
    ]) {
      expect(within(bar).getByRole("option", { name: `${page} Settings` })).toBeInTheDocument();
    }
    await user.type(within(bar).getByRole("combobox"), "certificates");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(router.state.location.pathname).toBe("/settings/certificates"));

    // A word a page is known by finds it too.
    const again = await openBar(user);
    await user.type(within(again).getByRole("combobox"), "mail relay");
    await user.keyboard("{Enter}");
    await waitFor(() => expect(router.state.location.pathname).toBe("/settings/notifications"));
  });

  it("leaves out the settings pages of the server the person may not see", async () => {
    const user = userEvent.setup();
    const { api } = panel();
    renderShell({
      modules: [],
      messages: shellMessages,
      api,
      can: (p) =>
        ![
          "core.module.read",
          "core.policy.read",
          "core.update_settings.read",
          "core.certificate.read",
        ].includes(p),
    });
    await screen.findByRole("navigation", { name: "Main" });
    const bar = await openBar(user);
    expect(
      await within(bar).findByRole("option", { name: "Notifications Settings" }),
    ).toBeInTheDocument();
    for (const page of ["Modules", "Rules", "Updates", "Certificates"]) {
      expect(
        within(bar).queryByRole("option", { name: `${page} Settings` }),
      ).not.toBeInTheDocument();
    }
  });

  it("starts a new resource of a kind", async () => {
    const user = userEvent.setup();
    const { api } = panel();
    const { router } = renderShell({ modules: [], messages: shellMessages, api });
    await screen.findByRole("navigation", { name: "Main" });
    const bar = await openBar(user);
    await user.click(await within(bar).findByRole("option", { name: "New webhook" }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/core/webhooks/new"));
  });

  it("offers people and accounts once, through the screens made for them", async () => {
    const user = userEvent.setup();
    const userKind = {
      ...webhookKind,
      name: "core.user",
      title: "User",
      plural: "users",
      prefix: "user",
      path: "/api/v1/core/users",
      actions: [],
    } as Kind;
    const operations = [webhookKind, userKind, accountKind].flatMap((k) => [
      {
        id: `list ${k.name}`,
        method: "GET",
        path: k.path,
        kind: k.name,
        operation: "list",
        permission: `${k.name}.read`,
        risk: "read",
        mutating: false,
        summary: "List",
      },
      {
        id: `create ${k.name}`,
        method: "POST",
        path: k.path,
        kind: k.name,
        operation: "create",
        permission: `${k.name}.create`,
        risk: "low",
        mutating: true,
        summary: "Create",
      },
    ]);
    const { api } = panel({
      "GET /api/v1/kinds": () => json({ kinds: [webhookKind, userKind, accountKind] }),
      "GET /api/v1/operations": () => json({ operations }),
    });
    renderShell({ modules: [], messages: shellMessages, api });
    await screen.findByRole("navigation", { name: "Main" });
    const bar = await openBar(user);
    const input = within(bar).getByRole("combobox");
    // The other kinds' lists still come from their generic screens.
    expect(await within(bar).findByRole("option", { name: /^Webhooks/ })).toBeInTheDocument();
    for (const [typed, list, add, generic] of [
      ["user", "Users", "Add a user", "New user"],
      ["account", "Accounts", "Open an account", "New account"],
    ] as const) {
      await user.clear(input);
      await user.type(input, typed);
      expect(within(bar).getAllByRole("option", { name: new RegExp(`^${list}`) })).toHaveLength(1);
      expect(within(bar).getByRole("option", { name: list })).toBeInTheDocument();
      expect(within(bar).getByRole("option", { name: add })).toBeInTheDocument();
      expect(within(bar).queryByRole("option", { name: generic })).not.toBeInTheDocument();
    }
  });

  it("offers what was opened recently", async () => {
    const user = userEvent.setup();
    window.localStorage.setItem(
      recentKey,
      JSON.stringify([
        { path: "/jobs/job_1", title: "Create webhook", what: "Job", at: Date.now() },
      ]),
    );
    const { api } = panel();
    const { router } = renderShell({ modules: [], messages: shellMessages, api });
    await screen.findByRole("navigation", { name: "Main" });
    const bar = await openBar(user);
    const group = await within(bar).findByRole("group", { name: "Recently opened" });
    await user.click(within(group).getByRole("option", { name: /Create webhook/ }));
    await waitFor(() => expect(router.state.location.pathname).toBe("/jobs/job_1"));
  });

  it("runs what the resource on screen offers", async () => {
    const user = userEvent.setup();
    const { api, sent } = panel({
      "POST /api/v1/core/webhooks/whk_01jq0000000000000000000001/actions/test": () =>
        json(changeSet({ id: "chg_test", title: "Send a test event to a webhook", risk: "low" })),
    });
    renderShell({
      modules: [],
      messages: shellMessages,
      path: "/core/webhooks/whk_01jq0000000000000000000001",
      api,
    });
    await screen.findByRole("heading", { level: 1, name: "https://hooks.example.com/racksail" });
    const bar = await openBar(user);
    const group = await within(bar).findByRole("group", {
      name: "Actions for https://hooks.example.com/racksail",
    });
    expect(
      within(group).getByRole("option", { name: "Edit https://hooks.example.com/racksail" }),
    ).toBeInTheDocument();
    expect(
      within(group).getByRole("option", { name: "Delete https://hooks.example.com/racksail" }),
    ).toBeInTheDocument();
    await user.click(within(group).getByRole("option", { name: "Send a test" }));
    expect(await screen.findByRole("dialog", { name: "Send a test" })).toBeInTheDocument();
    await waitFor(() => expect(sent.some((s) => s.path.endsWith("/actions/test"))).toBe(true));
  });

  it("undoes the last change made here", async () => {
    const user = userEvent.setup();
    const applied = changeSet({ state: "applied", dryRun: false });
    const undo = changeSet({ id: "chg_undo", title: "Undo: Update webhook", undoOf: applied.id });
    const { api, sent } = panel({
      "PUT /api/v1/core/webhooks/whk_01jq0000000000000000000001": () => json(changeSet()),
      [`POST /api/v1/changesets/${applied.id}/apply`]: () => json(applied),
      [`GET /api/v1/changesets/${applied.id}`]: () => json(applied),
      [`POST /api/v1/changesets/${applied.id}/undo`]: () => json(undo),
      "POST /api/v1/changesets/chg_undo/apply": () =>
        json({ ...undo, state: "applied", dryRun: false }),
      "GET /api/v1/changesets/chg_undo": () => json({ ...undo, state: "applied", dryRun: false }),
    });
    renderShell({
      modules: [],
      messages: shellMessages,
      path: "/core/webhooks/whk_01jq0000000000000000000001/edit",
      api,
    });
    await user.type(await screen.findByLabelText("Description"), "Ops");
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    await user.click(
      await within(await screen.findByRole("dialog")).findByRole("button", { name: "Apply" }),
    );
    await screen.findByText("Applied: Update webhook");
    const bar = await openBar(user);
    await user.click(await within(bar).findByRole("option", { name: "Undo “Update webhook”" }));
    await waitFor(() =>
      expect(sent.some((s) => s.path === "/api/v1/changesets/chg_undo/apply")).toBe(true),
    );
  });
});

describe("the command bar with every module on", () => {
  // Every bundled module adds its pages and commands, as on a server with
  // the all-in-one profile, whose labels share letters with many others.
  async function everything() {
    const history = createMemoryHistory({ initialEntries: ["/"] });
    renderApp(specApi(), "/", { history });
    await screen.findByRole("navigation", { name: "Main" }, { timeout: 60_000 });
    // The home page too: a test that ends while a page loads has the router
    // render that page once the test's window is gone, which fails the run.
    await screen.findByRole("heading", { level: 1, name: "Home" }, { timeout: 60_000 });
    return history;
  }

  const selected = (bar: HTMLElement) =>
    within(bar)
      .getAllByRole("option")
      .find((option) => option.getAttribute("aria-selected") === "true");

  /** An option's label, without what shows beside it. */
  const label = (option: Element | undefined) => option?.querySelector("span")?.textContent;

  it("puts what was typed first, for Enter to run, ahead of letters it shares with others", {
    timeout: 120_000,
  }, async () => {
    const user = userEvent.setup();
    const history = await everything();
    const run = async (typed: string) => {
      act(() => history.push("/"));
      const bar = await openBar(user);
      await within(bar).findByRole("option", { name: "Settings" }, { timeout: 30_000 });
      await user.type(within(bar).getByRole("combobox"), typed);
      await user.keyboard("{Enter}");
      await waitFor(() =>
        expect(screen.queryByRole("dialog", { name: "Command bar" })).not.toBeInTheDocument(),
      );
    };
    await run("dark");
    expect(document.documentElement).toHaveAttribute("data-theme", "dark");
    await run("contrast");
    expect(document.documentElement).toHaveAttribute("data-contrast", "high");
    for (const [typed, path, page] of [
      ["add site", "/web/sites/new", "Add a site"],
      ["Add a site", "/web/sites/new", "Add a site"],
      ["settings", "/settings", "Settings"],
      ["appearance", "/settings/appearance", "Appearance"],
      ["backup", "/backups", "Backups"],
    ] as const) {
      await run(typed);
      await waitFor(() => expect(history.location.pathname).toBe(path));
      // The page loads its module's screens the first time it opens, which
      // can take seconds on a busy machine; the last one would otherwise
      // still be loading when the test ends.
      await screen.findByRole("heading", { level: 1, name: page }, { timeout: 30_000 });
    }
  });

  it("selects an entry of the very name typed, for every entry it offers", {
    timeout: 120_000,
  }, async () => {
    const user = userEvent.setup();
    await everything();
    const bar = await openBar(user);
    await within(bar).findByRole("option", { name: "Settings" }, { timeout: 30_000 });
    const labels = [
      ...new Set(
        within(bar)
          .getAllByRole("option")
          .map((o) => label(o) ?? ""),
      ),
    ];
    expect(labels.length).toBeGreaterThan(150);
    const input = within(bar).getByRole("combobox");
    const missed = labels.filter((name) => {
      fireEvent.change(input, { target: { value: name } });
      return label(selected(bar)) !== name;
    });
    expect(missed).toEqual([]);
  });
});
