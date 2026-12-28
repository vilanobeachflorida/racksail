import { cleanup, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import { shellMessages } from "@/lib/i18n";
import { fakeApi, json, renderShell } from "@/test/render";
import { accountKind, changeSet, hiddenKind, webhookKind } from "@/test/resources";
import marketplace from "./index";
import messagesEntry from "./messages/en.json";
import messagesRest from "./messages/rest/en.json";
import { matching } from "./screens/browse";
import { fingerprint, keyOf } from "./screens/catalogs";
import screenMessages from "./screens/messages/en.json";

const messages = { ...messagesEntry, ...messagesRest };

type Route = (request: Request) => Response | Promise<Response>;

const catalog = "cat_01k70000000000000000000001";
const account = "acct_01k70000000000000000000001";

function listed(id: string, overrides: Record<string, unknown> = {}) {
  return {
    id,
    kind: "app",
    name: id[0]?.toUpperCase() + id.slice(1),
    version: "1.0.0",
    summary: `What ${id} does.`,
    licenseClass: "open-source",
    categories: ["productivity"],
    catalog,
    catalogName: "acme",
    catalogTitle: "Acme apps",
    official: false,
    path: `apps/${id}/recipe.yaml`,
    sha256: "0".repeat(64),
    ...overrides,
  };
}

const items = [
  listed("notes"),
  listed("shop", { licenseClass: "free-to-use", categories: ["commerce"] }),
  listed("sunrise", { kind: "theme", featured: true, categories: ["rounded"] }),
  listed("site-notes", { kind: "addon" }),
];

const fit = {
  ok: true,
  checks: [
    { check: "module", name: "notes", ok: true, message: "" },
    { check: "memory", ok: true, needMB: 64, haveMB: 8192, freeMB: 6000, message: "" },
    {
      check: "disk",
      ok: true,
      needMB: 10,
      haveMB: 40000,
      path: "/srv/racksail/accounts",
      message: "",
    },
  ],
};

const notes = {
  ...listed("notes"),
  recipe: {
    description: "A notebook for a team.",
    homepage: "https://notes.example.com/",
    inputs: [
      { name: "title", type: "string", label: "Title", required: true },
      { name: "password", type: "password", label: "Password", required: true },
      { name: "pages", type: "integer", label: "Pages", min: 1, max: 50, default: 5 },
    ],
    downloads: [
      {
        url: "https://downloads.example.com/notes-1.0.0.tar.gz",
        sha256: "a".repeat(64),
        size: 2048,
      },
    ],
    health: [{ type: "resource", target: "page" }],
  },
  trust: "third-party",
  license: "MIT",
  maintainers: [{ name: "Test maintainers", github: "example" }],
  places: ["account", "server"],
  place: "account",
  fit,
  installed: [],
};

const shop = {
  ...notes,
  ...listed("shop", { licenseClass: "free-to-use" }),
  license: "LicenseRef-Shop",
  notice:
    "Shop isn't open source: it is free to use, under LicenseRef-Shop. Accept its license to install it.",
  recipe: { inputs: [] },
  places: ["server"],
  place: "server",
};

const permissions = {
  hooks: ["validate", "observe"],
  read: [{ kind: "notes.page", fields: ["title", "owner"] }],
  secrets: true,
  resources: { cpu: "10%", memoryMB: 32 },
};

const siteNotes = {
  ...notes,
  ...listed("site-notes", { kind: "addon" }),
  recipe: {},
  places: ["server"],
  place: "server",
  addon: {
    id: "site-notes",
    name: "Site notes",
    version: "1.0.0",
    permissions,
    adminOnly: ["secrets.read"],
    hooks: [{ point: "notes.page.create.validate", kind: "validate" }],
    accounts: false,
    accountsReason: "it reads secrets",
    program: {
      url: "https://downloads.example.com/site-notes-1.0.0-linux-amd64.tar.gz",
      sha256: "b".repeat(64),
      size: 2048,
    },
  },
};

const installation = {
  id: "inst_01k70000000000000000000001",
  kind: "core.installation",
  scope: { level: "account", id: account },
  item: "notes",
  itemKind: "app",
  name: "Notes",
  version: "1.0.0",
  catalog,
  catalogName: "acme",
  official: false,
  license: "MIT",
  licenseClass: "open-source",
  recipeSha256: "c".repeat(64),
  indexSha256: "d".repeat(64),
  phase: "ready",
  health: [{ type: "resource", target: "page", ok: true, checkedAt: "2026-10-20T10:00:00Z" }],
  checkedAt: "2026-10-20T10:00:00Z",
  upgrade: "1.1.0",
  listed: true,
  strategy: "in-place",
  keepData: true,
  inputs: { title: "Welcome" },
  resources: [
    {
      name: "page",
      kind: "notes.page",
      id: "npage_01k70000000000000000000001",
      phase: "ready",
      data: true,
    },
  ],
  createdAt: "2026-10-01T10:00:00Z",
  updatedAt: "2026-10-01T10:00:00Z",
};

const officialKey = "XcuPOUMHZ4ZlrTbiQJFYpqUi3eTHGSn+VZ6s0dFRPhc=";

const catalogs = [
  {
    id: catalog,
    kind: "core.catalog",
    scope: { level: "server" },
    revision: 2,
    generation: 1,
    createdAt: "2026-10-01T10:00:00Z",
    updatedAt: "2026-10-01T10:00:00Z",
    spec: {
      name: "acme",
      title: "Acme apps",
      url: "https://catalog.acme.example/",
      keys: [officialKey],
    },
    status: {
      phase: "ready",
      items: 4,
      syncedAt: "2026-10-20T10:00:00Z",
      built: "2026-10-20T09:00:00Z",
      syncError: "https://catalog.acme.example/index.json answered 503 Service Unavailable",
    },
  },
];

function panel(routes: Record<string, Route> = {}) {
  const sent: { method: string; path: string; search: string; body: unknown }[] = [];
  const all: Record<string, Route> = {
    "GET /api/v1/kinds": () => json({ kinds: [accountKind] }),
    "GET /api/v1/catalog/items": () => json({ items }),
    [`GET /api/v1/marketplace/items/${catalog}/notes`]: () => json(notes),
    [`GET /api/v1/marketplace/items/${catalog}/shop`]: () => json(shop),
    [`GET /api/v1/marketplace/items/${catalog}/site-notes`]: () => json(siteNotes),
    "GET /api/v1/marketplace/installations": () => json({ installations: [installation] }),
    [`GET /api/v1/marketplace/installations/${installation.id}`]: () => json(installation),
    "GET /api/v1/core/accounts": () =>
      json({
        items: [{ id: account, kind: "core.account", spec: { name: "Acme", slug: "acme" } }],
      }),
    "GET /api/v1/core/catalogs": () => json({ items: catalogs }),
    "POST /api/v1/catalog/install": () =>
      json(changeSet({ id: "chg_install", title: "Install Notes 1.0.0" })),
    "POST /api/v1/marketplace/addons": () =>
      json(changeSet({ id: "chg_addon", title: "Install Site notes 1.0.0" })),
    [`POST /api/v1/catalog/installations/${installation.id}/upgrade`]: () =>
      json(changeSet({ id: "chg_upgrade", title: "Upgrade Notes to 1.1.0" })),
    [`POST /api/v1/catalog/installations/${installation.id}/uninstall`]: () =>
      json(changeSet({ id: "chg_uninstall", title: "Uninstall Notes" })),
    "POST /api/v1/core/catalogs": () =>
      json(changeSet({ id: "chg_catalog", title: "Add a catalog" })),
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

/** An installation whose catalog changed its recipe at the version installed. */
const revised = { ...installation, upgrade: "1.0.0", upgradeRevision: 2 };

/** An installation whose recipe snapshots its data before a new version. */
const keeping = { ...installation, strategy: "snapshot-then-replace" };

const revisedRoutes: Record<string, Route> = {
  "GET /api/v1/marketplace/installations": () => json({ installations: [revised] }),
  [`GET /api/v1/marketplace/installations/${installation.id}`]: () => json(revised),
};

function show(path: string, routes: Record<string, Route> = {}) {
  const p = panel(routes);
  renderShell({
    modules: [marketplace],
    messages: { ...shellMessages, ...messages },
    path,
    api: p.api,
  });
  return p;
}

describe("the marketplace's screens", () => {
  it("list what the catalogs offer, featured first, and narrow it down", async () => {
    const { sent } = show("/marketplace");
    const featured = await screen.findByRole("region", { name: "Featured" });
    expect(within(featured).getByText("Sunrise")).toBeInTheDocument();
    expect(screen.getByText("Notes")).toBeInTheDocument();
    expect(screen.getByText("Free to use").closest("[data-critical]")).not.toBeNull();
    await userEvent.type(screen.getByRole("searchbox", { name: "Search the marketplace" }), "shop");
    await waitFor(() => expect(screen.queryByText("Notes")).not.toBeInTheDocument());
    expect(screen.getByText("Shop")).toBeInTheDocument();
    await userEvent.clear(screen.getByRole("searchbox", { name: "Search the marketplace" }));
    await userEvent.click(screen.getByRole("button", { name: "Add-ons" }));
    expect(await screen.findByText("Site-notes")).toBeInTheDocument();
    expect(screen.queryByText("Notes")).not.toBeInTheDocument();
    await userEvent.click(
      screen.getByRole("checkbox", { name: "Show broken and unmaintained items" }),
    );
    await waitFor(() => expect(sent.some((r) => r.search.includes("hidden=true"))).toBe(true));
  });

  it("say what to do when the catalogs offer nothing", async () => {
    show("/marketplace", { "GET /api/v1/catalog/items": () => json({ items: [] }) });
    expect(await screen.findByText("Nothing to install yet")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open the catalogs" })).toHaveAttribute(
      "href",
      "/marketplace/catalogs",
    );
  });

  it("describe an item with its fit, before it is installed", async () => {
    show(`/marketplace/items/${catalog}/notes`);
    expect(await screen.findByRole("heading", { level: 1, name: "Notes" })).toBeInTheDocument();
    expect(screen.getByText("It needs the notes module, which is on.")).toBeInTheDocument();
    expect(
      screen.getByText(/It needs 10 MiB of free disk space, and \/srv\/racksail\/accounts has/),
    ).toBeInTheDocument();
    expect(screen.getByText(/not Racksail's own catalog/)).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Install" })).toHaveAttribute(
      "href",
      `/marketplace/items/${catalog}/notes/install`,
    );
  });

  it("title an item its catalog no longer lists as gone", async () => {
    show(`/marketplace/items/${catalog}/retired`);
    expect(
      await screen.findByRole("heading", {
        level: 1,
        name: "This item isn't in the catalog any more",
      }),
    ).toBeInTheDocument();
  });

  it("keep what doesn't fit from being installed, and say why", async () => {
    show(`/marketplace/items/${catalog}/notes`, {
      [`GET /api/v1/marketplace/items/${catalog}/notes`]: () =>
        json({
          ...notes,
          broken: true,
          fit: {
            ok: false,
            checks: [{ check: "arch", ok: false, arch: ["arm64"], have: "amd64", message: "" }],
          },
        }),
    });
    expect(await screen.findByRole("button", { name: "Install" })).toBeDisabled();
    expect(
      screen.getByText(/can't be installed until it's fixed/, { selector: "p" }),
    ).toBeInTheDocument();
    expect(
      screen.getByText("It runs on arm64 servers, and this one is amd64."),
    ).toBeInTheDocument();
  });

  it("name the hardware an item needs as people know it", async () => {
    show(`/marketplace/items/${catalog}/notes`, {
      [`GET /api/v1/marketplace/items/${catalog}/notes`]: () =>
        json({
          ...notes,
          fit: {
            ok: false,
            checks: [
              { check: "feature", name: "x86-64-v2", ok: false, message: "" },
              { check: "feature", name: "tpm", ok: true, message: "" },
              { check: "feature", name: "avx2", ok: true, message: "" },
            ],
          },
        }),
    });
    expect(
      await screen.findByText(
        "It needs a processor with x86-64-v2, which the server doesn't have.",
      ),
    ).toBeInTheDocument();
    expect(screen.getByText("It needs a TPM, which the server has.")).toBeInTheDocument();
    expect(
      screen.getByText("It needs the CPU feature avx2, which the server has."),
    ).toBeInTheDocument();
  });

  it("install an app with the values its recipe asks for, previewed first", async () => {
    const { sent } = show(`/marketplace/items/${catalog}/notes/install`);
    expect(await screen.findByRole("heading", { name: "Install Notes 1.0.0" })).toBeInTheDocument();
    // Where it goes comes first, as it can go into the account or onto the server.
    await userEvent.click(screen.getByRole("radio", { name: "Into an account" }));
    await userEvent.click(screen.getByRole("button", { name: "Continue" }));
    await userEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findAllByText("This is needed.")).toHaveLength(2);
    await userEvent.type(screen.getByRole("textbox", { name: /Title/ }), "Welcome");
    await userEvent.type(screen.getByLabelText(/Password/), "correct horse battery");
    await userEvent.click(screen.getByRole("button", { name: "Continue" }));
    await userEvent.click(await screen.findByRole("button", { name: "Preview the change" }));
    await waitFor(() => expect(sent.some((r) => r.path === "/api/v1/catalog/install")).toBe(true));
    const request = sent.find((r) => r.path === "/api/v1/catalog/install");
    expect(request?.search).toContain("dryRun=true");
    expect(request?.body).toEqual({
      catalog,
      item: "notes",
      scope: { level: "account", id: account },
      inputs: { title: "Welcome", password: "correct horse battery", pages: 5 },
    });
  });

  it("say what an empty domain comes to while the panel has no full host name", async () => {
    const domain = {
      name: "domain",
      type: "domain",
      label: "Domain",
      description: "Where Notes is served.",
    };
    const given = `\${inputs.${domain.name}}`;
    const web = { publish: true, host: given };
    const offer = async (inputs: unknown[], spec: unknown, temporaryNames = false) => {
      show(`/marketplace/items/${catalog}/notes/install`, {
        [`GET /api/v1/marketplace/items/${catalog}/notes`]: () =>
          json({
            ...notes,
            places: ["server"],
            place: "server",
            temporaryNames,
            recipe: { inputs, resources: [{ name: "app", kind: "containers.app", spec }] },
          }),
      });
      const field = await screen.findByRole("textbox", { name: /Domain/ });
      const said = field.getAttribute("aria-describedby") ?? "";
      const text = document.getElementById(said)?.textContent ?? "";
      cleanup();
      return text;
    };
    const port =
      /^Where Notes is served\. The panel has no full host name .* on a port of its own\./;
    expect(await offer([domain], { web })).toMatch(port);
    // A stack's interfaces are a list.
    expect(await offer([domain], { web: [{ service: "app", ...web }] })).toMatch(port);
    // It gets a temporary name, it needs a domain, or its domain is for something else.
    expect(await offer([domain], { web }, true)).toBe("Where Notes is served.");
    expect(await offer([{ ...domain, required: true }], { web })).toBe("Where Notes is served.");
    expect(await offer([domain], { domains: [given] })).toBe("Where Notes is served.");
  });

  it("check the settings of a later step as people leave them, not as they type", async () => {
    show(`/marketplace/items/${catalog}/notes/install`);
    expect(await screen.findByRole("heading", { name: "Install Notes 1.0.0" })).toBeInTheDocument();
    await userEvent.click(screen.getByRole("radio", { name: "Into an account" }));
    await userEvent.click(screen.getByRole("button", { name: "Continue" }));
    const pages = await screen.findByRole("spinbutton", { name: /Pages/ });
    await userEvent.clear(pages);
    await userEvent.type(pages, "0");
    expect(screen.queryByRole("alert")).not.toBeInTheDocument();
    expect(pages).not.toHaveAttribute("aria-invalid");
    await userEvent.tab();
    expect(await screen.findByText("Use 1 or more.")).toBeInTheDocument();
    expect(screen.queryByText(/need attention/)).not.toBeInTheDocument();

    // The step holds back what the recipe needs, counted, with focus on the first.
    await userEvent.clear(pages);
    await userEvent.type(pages, "5");
    await userEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(await screen.findByText("2 fields need attention.")).toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: /Title/ })).toHaveFocus();
  });

  it("show the notice of software that isn't open source, and install it only once accepted", async () => {
    const { sent } = show(`/marketplace/items/${catalog}/shop/install`);
    const notice = await screen.findByText(/Shop isn't open source/);
    expect(notice.closest("[data-critical]")).not.toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(
      await screen.findByText("Accept its license to install it, or go back."),
    ).toBeInTheDocument();
    await userEvent.click(screen.getByRole("checkbox", { name: /I accept the license of Shop/ }));
    await userEvent.click(screen.getByRole("button", { name: "Continue" }));
    await userEvent.click(await screen.findByRole("button", { name: "Preview the change" }));
    await waitFor(() => expect(sent.some((r) => r.path === "/api/v1/catalog/install")).toBe(true));
    expect(sent.find((r) => r.path === "/api/v1/catalog/install")?.body).toMatchObject({
      scope: { level: "server" },
      acceptLicense: true,
    });
  });

  it("install an add-on with the permissions approved on its permissions screen", async () => {
    const { sent } = show(`/marketplace/items/${catalog}/site-notes/install`);
    const screenOfPermissions = await screen.findByRole("region", {
      name: "What Site notes may see and do",
    });
    expect(screenOfPermissions).toHaveAttribute("data-critical");
    expect(within(screenOfPermissions).getByText(/Reads the secrets/)).toBeInTheDocument();
    expect(
      within(screenOfPermissions).getByText(/Only a server admin can approve this/),
    ).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Continue" }));
    expect(
      await screen.findByText("Approve what it asks for to install it, or go back."),
    ).toBeInTheDocument();
    await userEvent.click(
      screen.getByRole("checkbox", { name: "I approve everything Site notes asks for" }),
    );
    await userEvent.click(screen.getByRole("button", { name: "Continue" }));
    await userEvent.click(await screen.findByRole("button", { name: "Preview the change" }));
    await waitFor(() =>
      expect(sent.some((r) => r.path === "/api/v1/marketplace/addons")).toBe(true),
    );
    expect(sent.find((r) => r.path === "/api/v1/marketplace/addons")?.body).toEqual({
      catalog,
      item: "site-notes",
      scope: { level: "server" },
      approved: permissions,
    });
  });

  it("list what is installed, with its upgrades", async () => {
    show("/marketplace/installed");
    const row = (await screen.findByRole("link", { name: "Notes" })).closest("li") as HTMLElement;
    expect(within(row).getByText("1.1.0 available")).toBeInTheDocument();
    expect(within(row).getByText("1.0.0 in Acme")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Needs attention (0)" }));
    expect(await screen.findByText("Nothing needs attention.")).toBeInTheDocument();
  });

  it("title what was uninstalled as gone", async () => {
    show("/marketplace/installed/inst_01k70000000000000000000009");
    expect(
      await screen.findByRole("heading", { level: 1, name: "It isn't installed any more" }),
    ).toBeInTheDocument();
  });

  it("lead to what an installation made, but not to what has no screen of its own", async () => {
    // A site has screens; a DNS record's kind is hidden, and its zone shows it.
    const siteKind = {
      ...webhookKind,
      name: "web.site",
      module: "web",
      title: "Site",
      plural: "sites",
      prefix: "site",
    };
    const recordKind = {
      ...hiddenKind,
      name: "dns.record",
      module: "dns",
      title: "DNS record",
      plural: "records",
      prefix: "rec",
    };
    const site = "site_01k70000000000000000000001";
    show(`/marketplace/installed/${installation.id}`, {
      "GET /api/v1/kinds": () => json({ kinds: [accountKind, siteKind, recordKind] }),
      [`GET /api/v1/marketplace/installations/${installation.id}`]: () =>
        json({
          ...installation,
          resources: [
            { name: "site", kind: "web.site", id: site, phase: "ready" },
            {
              name: "mx",
              kind: "dns.record",
              id: "rec_01k70000000000000000000001",
              phase: "ready",
            },
          ],
        }),
    });
    expect(await screen.findByRole("link", { name: "Site" })).toHaveAttribute(
      "href",
      `/web/sites/${site}`,
    );
    expect(screen.getByText("DNS record")).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: "DNS record" })).not.toBeInTheDocument();
  });

  it("tell a check that waits for what is still being made from one that fails", async () => {
    const checkedAt = "2026-10-20T10:00:00Z";
    show(`/marketplace/installed/${installation.id}`, {
      [`GET /api/v1/marketplace/installations/${installation.id}`]: () =>
        json({
          ...installation,
          phase: "applying",
          message: "Waiting for what it made to be ready.",
          health: [
            { type: "resource", target: "model", ok: false, pending: true, checkedAt },
            { type: "resource", target: "page", ok: false, message: "page is failed", checkedAt },
          ],
        }),
    });
    // Nothing is wrong yet, so the installation's state isn't a warning.
    const state = await screen.findByText("Waiting for what it made to be ready.");
    expect(state.closest('[role="status"]')).not.toBeNull();
    const dot = (target: string) =>
      screen
        .getAllByText(target, { selector: "code" })[0]
        ?.closest('[data-slot="status-dot"]')
        ?.getAttribute("data-status");
    expect(dot("model")).toBe("pending");
    expect(dot("page")).toBe("error");
  });

  it("upgrade and uninstall what is installed, each previewed", async () => {
    const { sent } = show(`/marketplace/installed/${installation.id}`);
    await userEvent.click(await screen.findByRole("button", { name: "Upgrade to 1.1.0" }));
    await waitFor(() => expect(sent.some((r) => r.path.endsWith("/upgrade"))).toBe(true));
    expect(sent.find((r) => r.path.endsWith("/upgrade"))?.search).toContain("dryRun=true");
    await userEvent.keyboard("{Escape}");
    await userEvent.click(screen.getByRole("switch", { name: "Keep what holds data" }));
    await userEvent.click(screen.getByRole("button", { name: "Preview the uninstall" }));
    await waitFor(() => expect(sent.some((r) => r.path.endsWith("/uninstall"))).toBe(true));
    expect(sent.find((r) => r.path.endsWith("/uninstall"))?.body).toEqual({ keepData: false });
    expect(screen.getByText("c".repeat(64))).toBeInTheDocument();
  });

  it.each([
    { version: "2.9.1", upgrade: "3.0.0", major: true },
    { version: "9.8", upgrade: "10.0", major: true },
    { version: "2.9.1", upgrade: "2.10.0", major: false },
    { version: "2026.12.5", upgrade: "2027.1.0", major: false },
  ])("ask to read the release notes of $upgrade after $version: $major", async (offered) => {
    const { major, ...versions } = offered;
    show(`/marketplace/installed/${installation.id}`, {
      [`GET /api/v1/marketplace/installations/${installation.id}`]: () =>
        json({ ...installation, ...versions }),
    });
    await screen.findByRole("button", { name: `Upgrade to ${versions.upgrade}` });
    expect(screen.queryAllByText(/Read the release notes of Notes/)).toHaveLength(major ? 1 : 0);
  });

  it("list a newer revision of an item's recipe as one that keeps its version", async () => {
    show("/marketplace/installed", revisedRoutes);
    const row = (await screen.findByRole("link", { name: "Notes" })).closest("li") as HTMLElement;
    expect(within(row).getByText("New revision available")).toBeInTheDocument();
  });

  it("offer the upgrade to a newer revision of an item's recipe", async () => {
    const { sent } = show(`/marketplace/installed/${installation.id}`, revisedRoutes);
    expect(
      await screen.findByText("A new revision of its recipe is available"),
    ).toBeInTheDocument();
    expect(screen.getByText(/it keeps 1\.0\.0\./)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Upgrade to the new revision" }));
    await waitFor(() => expect(sent.some((r) => r.path.endsWith("/upgrade"))).toBe(true));
  });

  it("say a new version of an item that keeps data snapshots the data first", async () => {
    show(`/marketplace/installed/${installation.id}`, {
      [`GET /api/v1/marketplace/installations/${installation.id}`]: () => json(keeping),
    });
    expect(
      await screen.findByText(/Its data is snapshotted first, then it moves to the new version\./),
    ).toBeInTheDocument();
  });

  it("say a new revision of an item that keeps data leaves the data as it is", async () => {
    show(`/marketplace/installed/${installation.id}`, {
      [`GET /api/v1/marketplace/installations/${installation.id}`]: () =>
        json({ ...keeping, upgrade: "1.0.0", upgradeRevision: 2 }),
    });
    expect(
      await screen.findByText(/its data isn't snapshotted first as it is for a new version/),
    ).toBeInTheDocument();
    expect(screen.queryByText(/Its data is snapshotted first/)).not.toBeInTheDocument();
  });

  it("list the catalogs with their keys' fingerprints, and add one", async () => {
    const { sent } = show("/marketplace/catalogs");
    expect(await screen.findByText("Acme apps")).toBeInTheDocument();
    expect(screen.getByText("Can't be fetched")).toBeInTheDocument();
    expect(await screen.findByText((await fingerprint(officialKey)) ?? "")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Add a catalog" }));
    await userEvent.click(screen.getByRole("button", { name: "Preview the change" }));
    expect(await screen.findByText("Paste the catalog's public key.")).toBeInTheDocument();
    await userEvent.type(screen.getByRole("textbox", { name: /Title/ }), "Beta apps");
    await userEvent.type(screen.getByRole("textbox", { name: /Name/ }), "beta");
    await userEvent.type(screen.getByRole("textbox", { name: /URL/ }), "https://beta.example.com/");
    const key = screen.getByRole("textbox", { name: /Public key/ });
    // Until the key is whole, the form says it isn't one, then shows its fingerprint.
    await userEvent.type(key, "# beta\nXcuPOUMH");
    expect(await screen.findByText("This isn't an Ed25519 public key.")).toBeInTheDocument();
    await userEvent.clear(key);
    await userEvent.type(key, `# beta\n${officialKey}`);
    // The list shows the same fingerprint already, so one of them is no sign of the form's.
    const shown = (await fingerprint(officialKey)) ?? "-";
    await waitFor(() => expect(screen.getAllByText(shown)).toHaveLength(2));
    expect(screen.queryByText("This isn't an Ed25519 public key.")).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Preview the change" }));
    await waitFor(() =>
      expect(sent.some((r) => r.method === "POST" && r.path === "/api/v1/core/catalogs")).toBe(
        true,
      ),
    );
    expect(
      sent.find((r) => r.method === "POST" && r.path === "/api/v1/core/catalogs")?.body,
    ).toEqual({
      spec: {
        name: "beta",
        title: "Beta apps",
        url: "https://beta.example.com/",
        keys: [officialKey],
      },
    });
  });
});

describe("what the marketplace adds to other screens", () => {
  it("shows what is installed on the home screen", async () => {
    show("/");
    expect(await screen.findByText("1 item installed")).toBeInTheDocument();
    expect(screen.getByText("1 upgrade available")).toBeInTheDocument();
  });
});

describe("the marketplace's helpers", () => {
  it("narrow items down by words, kind, category and catalog", () => {
    expect(matching(items, { q: "team notes", kind: "", category: "", catalog: "" })).toEqual([]);
    expect(
      matching(items, { q: "notes", kind: "", category: "", catalog: "" }).map((i) => i.id),
    ).toEqual(["notes", "site-notes"]);
    expect(
      matching(items, { q: "", kind: "theme", category: "", catalog: "" }).map((i) => i.id),
    ).toEqual(["sunrise"]);
    expect(
      matching(items, { q: "", kind: "", category: "commerce", catalog: "acme" }).map((i) => i.id),
    ).toEqual(["shop"]);
    expect(matching(items, { q: "", kind: "", category: "", catalog: "other" })).toEqual([]);
  });

  it("read a catalog's key and its fingerprint", async () => {
    expect(keyOf("# acme\n\n  XcuPOUMHZ4ZlrTbiQJFYpqUi3eTHGSn+VZ6s0dFRPhc=  \n")).toBe(officialKey);
    expect(await fingerprint(officialKey)).toMatch(/^SHA256:[A-Za-z0-9+/]{43}$/);
    expect(await fingerprint("not a key")).toBeNull();
  });

  it("have every message the screens name, in one catalog or the other", () => {
    const ids = [...Object.keys(messages), ...Object.keys(screenMessages)];
    expect(ids.filter((id, i) => ids.indexOf(id) !== i)).toEqual([]);
  });
});
