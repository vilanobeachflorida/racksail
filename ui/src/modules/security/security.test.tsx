import { parse } from "@formatjs/icu-messageformat-parser";
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { renderHook, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import type { Kind, Resource } from "@/app/screens/resources/kinds";
import { shellMessages } from "@/lib/i18n";
import type { ResourceCommandContext, ResourceContext } from "@/modules/types";
import {
  fakeApi,
  fakeLive,
  json,
  Providers,
  renderShell,
  renderWithProviders,
} from "@/test/render";
import { changeSet } from "@/test/resources";
import { type Finding, useAccountFindings } from "./api";
import security from "./index";
import entryWords from "./messages/en.json";
import errors from "./messages/errors/en.json";
import restWords from "./messages/rest/en.json";
import rest from "./rest";
import screens from "./screens/messages/en.json";

const entry = { ...entryWords, ...restWords };

const account = "acct_01jq0000000000000000000001";

const finding: Finding = {
  id: "f0123456789abcdef01234567",
  account,
  scope: { level: "account", id: account },
  path: "sites/blog/wp-content/uploads/thumb.php",
  engine: "rules",
  rule: "php.shell.wso",
  title: "The WSO (Web Shell by oRb) shell",
  severity: "critical",
  state: "open",
  firstSeen: "2026-11-09T03:00:00Z",
  lastSeen: "2026-11-10T03:00:00Z",
};

function reply(body: unknown) {
  return () =>
    new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
}

describe("security scanning", () => {
  it("keeps the screens' words and the errors' apart from what loads with the shell, all valid", () => {
    const broken: string[] = [];
    const check = (catalog: Record<string, string>, prefix: string) => {
      for (const [id, text] of Object.entries(catalog)) {
        expect(id.startsWith(prefix), id).toBe(true);
        try {
          parse(text, { requiresOtherClause: true });
        } catch (error) {
          broken.push(`${id}: ${(error as Error).message}`);
        }
      }
    };
    check(entry, "security.");
    check(screens, "security.");
    check(errors, "error.security.");
    expect(broken).toEqual([]);
    const ids = [entry, screens, errors].flatMap((catalog) => Object.keys(catalog));
    expect(ids.filter((id, i) => ids.indexOf(id) !== i)).toEqual([]);
  });

  it("has words for every inbox item it offers actions for", () => {
    for (const group of rest.inbox ?? []) {
      for (const code of group.codes) {
        expect(Object.keys(restWords)).toContain(`security.inbox.${code}`);
      }
    }
  });

  it("opens a site's security tab from the command bar", () => {
    const command = rest.resourceCommands?.find((c) => c.id === "site-findings");
    expect(command?.kinds).toEqual(["web.site"]);
    expect(Object.keys(restWords)).toContain(command?.label.id);
    const navigate = vi.fn();
    void command?.run({
      navigate,
      kind: "web.site",
      resource: { id: "site_01jq0000000000000000000001" },
    } as unknown as ResourceCommandContext);
    expect(navigate).toHaveBeenCalledWith(
      "/web/sites/site_01jq0000000000000000000001?tab=security.findings",
    );
  });

  it("keeps in the shell's catalogs what the shell shows before a screen opens", () => {
    const shown = [
      security.name,
      rest.description,
      ...(security.nav ?? []).map((e) => e.label),
      ...(security.routes ?? []).map((r) => r.title),
      ...(security.homeCards ?? []).map((c) => c.title),
      ...(rest.settings ?? []).flatMap((p) => [p.title, p.description]),
      ...(rest.commands ?? []).map((c) => c.label),
      ...(rest.tabs ?? []).map((t) => t.title),
    ];
    expect(shown.map((d) => d?.id).filter((id) => !id || !(id in entry))).toEqual([]);
  });

  it("names each screen and shows the module only to those who may read findings", () => {
    const titles = (security.routes ?? []).map((r) => r.title.id);
    expect(new Set(titles).size).toBe(titles.length);
    for (const id of titles) {
      expect(Object.keys(entryWords)).toContain(id);
    }
    expect((security.nav ?? []).map((n) => n.permission)).toEqual(["security.finding.read"]);
  });

  it("names the new scan's route as its page is headed", () => {
    const route = (security.routes ?? []).find((r) => r.path === "/scans/new");
    const words: Record<string, string> = entryWords;
    expect(route && words[route.title.id]).toBe(screens["security.scans.add"]);
  });

  it("lists findings a page at a time", async () => {
    const cursors: string[] = [];
    const next = { ...finding, id: "f0123456789abcdef01234568", path: "sites/blog/old.php" };
    const api = fakeApi({
      "GET /api/v1/security/findings": (request) => {
        const cursor = new URL(request.url).searchParams.get("cursor") ?? "";
        cursors.push(cursor);
        return reply(cursor === "" ? { items: [finding], next: "page-2" } : { items: [next] })();
      },
    });
    show(api, "/security/findings");
    expect(await screen.findByText(finding.path)).toBeTruthy();
    expect(screen.queryByText(next.path)).toBeNull();
    await userEvent.click(screen.getByRole("button", { name: "Show more" }));
    expect(await screen.findByText(next.path)).toBeTruthy();
    expect(cursors).toEqual(["", "page-2"]);
    expect(screen.queryByRole("button", { name: "Show more" })).toBeNull();
  });

  it("previews a quarantine, then sends it with the preview's key until it's done", async () => {
    const sent: { dryRun: boolean; key: string | null }[] = [];
    let fail = true;
    const api = fakeApi({
      "GET /api/v1/security/findings": reply({ items: [finding] }),
      "POST /api/v1/security/findings/f0123456789abcdef01234567/quarantine": (request) => {
        const dryRun = new URL(request.url).searchParams.get("dryRun") === "true";
        sent.push({ dryRun, key: request.headers.get("Idempotency-Key") });
        if (!dryRun && fail) {
          fail = false;
          return problem(503, "unavailable");
        }
        return reply(quarantined)();
      },
    });
    show(api, "/security/findings");
    expect(await screen.findByText(finding.path)).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Quarantine" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(
      await within(dialog).findByText(/moves into quarantine.+deleted for good on/),
    ).toBeTruthy();
    expect(sent).toEqual([{ dryRun: true, key: null }]);

    // The first try fails and the dialog stays open; the second is sent
    // with the same key, so the server answers it as one request.
    const confirm = within(dialog).getByRole("button", { name: "Quarantine" });
    await userEvent.click(confirm);
    await waitFor(() => expect(sent).toHaveLength(2));
    expect(screen.getByRole("alertdialog")).toBeTruthy();
    await userEvent.click(within(dialog).getByRole("button", { name: "Quarantine" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(sent).toHaveLength(3);
    const [, first, second] = sent;
    expect(first?.dryRun || second?.dryRun).toBe(false);
    expect(first?.key).toMatch(/^[0-9a-f-]{36}$/);
    expect(second?.key).toBe(first?.key);
  });

  it("says why a preview didn't work and sends nothing until one does", async () => {
    const sent: boolean[] = [];
    const api = fakeApi({
      "GET /api/v1/security/findings": reply({ items: [finding] }),
      "POST /api/v1/security/findings/f0123456789abcdef01234567/state": (request) => {
        sent.push(new URL(request.url).searchParams.get("dryRun") === "true");
        return problem(409, "security.file_moved", { path: finding.path });
      },
    });
    show(api, "/security/findings");
    expect(await screen.findByText(finding.path)).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "It's safe" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(await within(dialog).findByText(/The preview didn't work/)).toBeTruthy();
    await userEvent.click(within(dialog).getByRole("button", { name: "Preview again" }));
    await waitFor(() => expect(sent).toEqual([true, true]));
    expect(await within(dialog).findByText(/The preview didn't work/)).toBeTruthy();
    expect(screen.getByRole("alertdialog")).toBeTruthy();
  });

  it("puts a quarantined file back under another name, previewing each name", async () => {
    const sent: { dryRun: boolean; key: string | null; path: string }[] = [];
    const api = fakeApi({
      "GET /api/v1/security/quarantine": reply({ items: [quarantined] }),
      "POST /api/v1/security/quarantine/q0123456789abcdef01234567/restore": async (request) => {
        const { path } = (await request.json()) as { path: string };
        sent.push({
          dryRun: new URL(request.url).searchParams.get("dryRun") === "true",
          key: request.headers.get("Idempotency-Key"),
          path,
        });
        if (path === quarantined.path) {
          return problem(409, "security.restore_taken", { path });
        }
        return reply({ ...quarantined, path })();
      },
    });
    show(api, "/security/quarantine");
    expect(await screen.findByText(quarantined.path)).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Put back" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(await within(dialog).findByText(/There is a file at/)).toBeTruthy();

    const field = within(dialog).getByLabelText("Put it back at");
    await userEvent.clear(field);
    await userEvent.type(field, "sites/blog/thumb.php.found");
    expect(await within(dialog).findByText(/thumb.php.found is free/)).toBeTruthy();
    await userEvent.click(within(dialog).getByRole("button", { name: "Put back" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    const last = sent.at(-1);
    expect(last).toMatchObject({ dryRun: false, path: "sites/blog/thumb.php.found" });
    expect(last?.key).toMatch(/^[0-9a-f-]{36}$/);
    expect(sent.filter((r) => !r.dryRun)).toHaveLength(1);
  });

  it("shows open findings first and the others on their own tabs", async () => {
    const states: string[] = [];
    const api = fakeApi({
      "GET /api/v1/security/findings": (request) => {
        states.push(new URL(request.url).searchParams.get("state") ?? "all");
        return reply({ items: [] })();
      },
    });
    show(api, "/security/findings");
    expect(await screen.findByText("Nothing needs a look")).toBeTruthy();
    await userEvent.click(screen.getByRole("tab", { name: "Safe" }));
    expect(await screen.findByText("Nothing is marked as safe")).toBeTruthy();
    await userEvent.click(screen.getByRole("tab", { name: "All" }));
    expect(await screen.findByText("Nothing found")).toBeTruthy();
    expect(states).toEqual(["open", "ignored", "all"]);
  });

  it("shows a file inside an upload by its name in the upload, which can't be quarantined", async () => {
    const inUpload: Finding = {
      ...finding,
      path: "sites/blog/uploads/theme.zip",
      entry: "theme/shell.php",
    };
    const api = fakeApi({ "GET /api/v1/security/findings": reply({ items: [inUpload] }) });
    show(api, "/security/findings");
    expect(await screen.findByText("theme/shell.php in sites/blog/uploads/theme.zip")).toBeTruthy();
    expect(screen.getByRole("button", { name: "It's safe" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Quarantine" })).toBeNull();
  });

  it("counts what needs a look whole, from the summary", async () => {
    const api = fakeApi({
      "GET /api/v1/security/summary": reply({
        open: 1203,
        severity: { critical: 1203 },
        quarantined: 0,
      }),
      "GET /api/v1/security/runs": reply({ items: [] }),
    });
    show(api, "/security");
    expect(await screen.findByText("1203")).toBeTruthy();
    expect(await screen.findByText("0")).toBeTruthy();
  });

  it("leaves the quarantine's count out for someone who may not see it", async () => {
    const api = fakeApi({
      "GET /api/v1/security/summary": reply({ open: 4, severity: { high: 4 } }),
      "GET /api/v1/security/runs": reply({ items: [] }),
    });
    show(api, "/security");
    expect(await screen.findByText("4")).toBeTruthy();
    expect(screen.getAllByText("—").length).toBeGreaterThan(0);
  });

  it("says on the home card how many findings need a look and keeps it live", async () => {
    let open = 0;
    const { live, sources } = fakeLive();
    const api = fakeApi({
      "GET /api/v1/security/summary": () => reply({ open, severity: {}, quarantined: 0 })(),
    });
    renderShell({
      modules: [security],
      messages: { ...shellMessages, ...entry, ...screens, ...errors },
      path: "/",
      api,
      states: { security: "on" },
      live,
    });
    expect(await screen.findByText("Nothing found that needs a look")).toBeTruthy();
    open = 3;
    // The timeline's events come over its one open connection.
    const events = sources.findLast((s) => s.url === "/api/v1/events/stream" && !s.closed);
    expect(events).toBeTruthy();
    events?.open();
    events?.emit("event", { type: "security.finding.created" });
    expect(await screen.findByText("3 findings need a look")).toBeTruthy();
  });

  it("allows ClamAV from its settings page through a preview", async () => {
    let body: unknown;
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds }),
      "GET /api/v1/modules/security": () => json(moduleInfo),
      "GET /api/v1/core/modules/mod_security": () =>
        json(resourceOf("mod_security", "core.module", { module: "security", enabled: true })),
      "PUT /api/v1/core/modules/mod_security": async (request) => {
        body = await request.json();
        return json(changeSet({ id: "chg_clamav", title: "Allow ClamAV", risk: "low" }));
      },
    });
    show(api, "/settings/security/general");
    expect(await screen.findByText("Not allowed")).toBeTruthy();
    expect(screen.getByText(/About 30 MB to download and 400 MB on disk/)).toBeTruthy();
    expect(
      screen.getByLabelText("Keep site files holding a web shell from going live"),
    ).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Allow ClamAV" }));
    await waitFor(() =>
      expect(body).toEqual({
        spec: { module: "security", enabled: true, optIn: ["clamav"] },
        revision: 3,
      }),
    );
  });

  it("shows the settings as they are to someone who may not change them", async () => {
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds }),
      "GET /api/v1/modules/security": () => json(moduleInfo),
      "GET /api/v1/core/modules/mod_security": () =>
        json(
          resourceOf("mod_security", "core.module", {
            module: "security",
            enabled: true,
            settings: { blockDeploys: false },
          }),
        ),
    });
    renderShell({
      modules: [security],
      messages: { ...shellMessages, ...entry, ...errors },
      path: "/settings/security/general",
      api,
      states: { security: "on" },
      can: (permission) => permission === "core.module.read",
    });
    expect(
      await screen.findByText("Keep site files holding a web shell from going live"),
    ).toBeTruthy();
    expect(screen.getByText("Off")).toBeTruthy();
    expect(screen.getByText("Only someone who may change modules can change these.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Preview the change" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Allow ClamAV" })).toBeNull();
  });

  it("runs a scan from the module's own list after a preview, and links to its form", async () => {
    let action = "";
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds }),
      "GET /api/v1/security/scans": () => json({ items: [scan] }),
      "POST /api/v1/security/scans/secscan_1/actions/run": (request) => {
        action = new URL(request.url).searchParams.get("dryRun") ?? "";
        return json(changeSet({ id: "chg_run", title: "Scan now", risk: "low" }));
      },
    });
    show(api, "/security/scans");
    expect(await screen.findByText("nightly")).toBeTruthy();
    expect(screen.getByText("Web shells and malware")).toBeTruthy();
    expect(screen.getByText("Every day at 3:00 UTC, and on new files")).toBeTruthy();
    expect(screen.getByRole("link", { name: "Edit" })).toHaveAttribute(
      "href",
      "/security/scans/secscan_1/edit",
    );
    expect(screen.getByRole("link", { name: "Add a scan" })).toHaveAttribute(
      "href",
      "/security/scans/new",
    );
    await userEvent.click(screen.getByRole("button", { name: "Scan now" }));
    await waitFor(() => expect(action).toBe("true"));
    expect(await screen.findByRole("dialog")).toBeTruthy();
  });

  it("checks the system files and accepts their changes from the integrity screen", async () => {
    const actions: string[] = [];
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds }),
      "GET /api/v1/security/integrity/report": () => json(report),
      "POST /api/v1/security/integrity/secint_1/actions/accept": () => {
        actions.push("accept");
        return json(changeSet({ id: "chg_accept", title: "Accept", risk: "medium" }));
      },
    });
    show(api, "/security/changes");
    expect(await screen.findByText("The key the files are hashed with changed")).toBeTruthy();
    expect(screen.getByText("/etc/ssh/sshd_config")).toBeTruthy();
    expect(await screen.findByRole("button", { name: "Check now" })).toBeTruthy();
    await userEvent.click(screen.getByRole("button", { name: "Accept changes" }));
    await waitFor(() => expect(actions).toEqual(["accept"]));
  });

  it("shows sections only to those who may open them", async () => {
    const api = fakeApi({ "GET /api/v1/security/findings": reply({ items: [] }) });
    renderShell({
      modules: [security],
      messages: { ...shellMessages, ...entry, ...errors },
      path: "/security/findings",
      api,
      states: { security: "on" },
      can: (permission) => permission === "security.finding.read",
    });
    const nav = await screen.findByRole("navigation", { name: "Security scanning" });
    expect(within(nav).getByRole("link", { name: "Findings" })).toBeTruthy();
    expect(within(nav).queryByRole("link", { name: "Scans" })).toBeNull();
    expect(within(nav).queryByRole("link", { name: "Quarantine" })).toBeNull();
  });

  it("loads the findings again as scans find", async () => {
    let reads = 0;
    const { live, sources } = fakeLive();
    const api = fakeApi({
      "GET /api/v1/security/findings": () => {
        reads++;
        return reply({ items: reads > 1 ? [finding] : [] })();
      },
    });
    renderShell({
      modules: [security],
      messages: { ...shellMessages, ...entry, ...errors },
      path: "/security/findings",
      api,
      states: { security: "on" },
      live,
    });
    expect(await screen.findByText("Nothing needs a look")).toBeTruthy();
    // The timeline's events come over its one open connection.
    const events = sources.findLast((s) => s.url === "/api/v1/events/stream" && !s.closed);
    expect(events).toBeTruthy();
    events?.open();
    events?.emit("event", { type: "security.finding.created" });
    expect(await screen.findByText(finding.path)).toBeTruthy();
  });

  it("pages a site's findings by the site, whose folder the server knows", async () => {
    const queries: string[] = [];
    const next = { ...finding, id: "f0123456789abcdef01234568", path: "sites/blog/old.php" };
    const api = fakeApi({
      "GET /api/v1/security/findings": (request) => {
        const url = new URL(request.url);
        queries.push(
          `${url.searchParams.get("site")}|${url.searchParams.get("folder")}|${url.searchParams.get("cursor") ?? ""}`,
        );
        return reply(
          url.searchParams.get("cursor") ? { items: [next] } : { items: [finding], next: "p2" },
        )();
      },
    });
    const site = "site_01jq0000000000000000000001";
    const { result } = renderHook(() => useAccountFindings(account, site), {
      wrapper: ({ children }) => <Providers api={api}>{children}</Providers>,
    });
    await waitFor(() => expect(result.current.data?.pages).toHaveLength(1));
    expect(result.current.hasNextPage).toBe(true);
    await result.current.fetchNextPage();
    await waitFor(() => expect(result.current.data?.pages).toHaveLength(2));
    expect(result.current.data?.pages.flatMap((p) => p.items ?? []).map((f) => f.path)).toEqual([
      finding.path,
      next.path,
    ]);
    expect(queries).toEqual([`${site}|null|`, `${site}|null|p2`]);
  });

  it("lists a site's findings on its tab by the site rather than a folder of its own", async () => {
    const queries: URLSearchParams[] = [];
    const api = fakeApi({
      "GET /api/v1/security/findings": (request) => {
        queries.push(new URL(request.url).searchParams);
        return reply({ items: [finding] })();
      },
    });
    const tab = (rest.tabs ?? []).find((t) => t.kinds.includes("web.site"));
    if (!tab) {
      throw new Error("no tab for sites");
    }
    const { default: Tab } = await tab.tab();
    const site = {
      id: "site_01jq0000000000000000000001",
      kind: "web.site",
      scope: { level: "account", id: account },
      generation: 1,
      revision: 1,
      createdAt: "2026-11-09T03:00:00Z",
      updatedAt: "2026-11-09T03:00:00Z",
      spec: { name: "blog" },
    } as ResourceContext["resource"];
    const root = createRootRoute({ component: () => <Tab kind="web.site" resource={site} /> });
    const router = createRouter({ routeTree: root, history: createMemoryHistory() });
    renderWithProviders(<RouterProvider router={router} />, {
      api,
      messages: { ...shellMessages, ...entry, ...screens, ...errors },
    });
    expect(await screen.findByText(finding.path)).toBeTruthy();
    expect(queries.map((q) => [q.get("account"), q.get("site"), q.get("folder")])).toEqual([
      [account, site.id, null],
    ]);
  });
});

const quarantined = {
  id: "q0123456789abcdef01234567",
  account,
  scope: finding.scope,
  path: finding.path,
  size: 42,
  sha256: "0".repeat(64),
  mode: 420,
  reason: finding.title,
  at: "2026-11-10T03:01:00Z",
  expires: "2027-02-08T03:01:00Z",
};

function problem(status: number, code: string, params: Record<string, string> = {}) {
  return new Response(JSON.stringify({ title: "Refused", status, code, params }), {
    status,
    headers: { "Content-Type": "application/problem+json" },
  });
}

function show(api: ReturnType<typeof fakeApi>, path: string) {
  renderShell({
    modules: [security],
    messages: { ...shellMessages, ...entry, ...errors },
    path,
    api,
    states: { security: "on" },
  });
}

function kindOf(name: string, plural: string, path: string, actions: string[] = []): Kind {
  return {
    name,
    module: name.split(".")[0],
    title: name,
    plural,
    description: `${name} for tests.`,
    prefix: plural.slice(0, 4),
    scope: "server",
    path,
    risks: { create: "low", update: "low", delete: "low" },
    actions: actions.map((a) => ({ name: a, title: a, summary: a, risk: "low" })),
    indexes: [],
    events: [],
    backup: { covered: false },
    ui: { titleField: "name" },
    spec: { type: "object", properties: {} },
    status: { type: "object", properties: {} },
    inputs: {},
    outputs: {},
  } as unknown as Kind;
}

const kinds = [
  kindOf("core.module", "modules", "/api/v1/core/modules"),
  kindOf("security.scan", "scans", "/api/v1/security/scans", ["run"]),
  kindOf("security.integrity", "integrity", "/api/v1/security/integrity", ["check", "accept"]),
];

function resourceOf(id: string, kind: string, spec: unknown, status: unknown = {}): Resource {
  return {
    id,
    kind,
    scope: { level: "server" },
    generation: 1,
    revision: 3,
    createdAt: "2026-10-01T10:00:00Z",
    updatedAt: "2026-10-18T10:00:00Z",
    spec,
    status,
  } as Resource;
}

const scan = resourceOf(
  "secscan_1",
  "security.scan",
  { name: "nightly", webShells: true, malware: true, schedule: "daily", hour: 3, onUpload: true },
  {
    open: 2,
    last: {
      run: "r1",
      started: "2026-11-10T03:00:00Z",
      outcome: "ok",
      files: 10,
      bytes: 1,
      found: 0,
    },
  },
);

const moduleInfo = {
  resource: "mod_security",
  manifest: {
    id: "security",
    name: "Security scanning",
    upstream: [
      {
        id: "clamav",
        name: "ClamAV",
        license: "GPL-2.0-only",
        optIn: true,
        downloadMB: 30,
        diskMB: 400,
      },
    ],
    settings: {
      type: "object",
      properties: {
        maxFileMB: { type: "integer", minimum: 1, maximum: 2048, default: 100 },
        blockDeploys: { type: "boolean", default: true },
      },
    },
  },
};

const report = {
  integrity: "secint_1",
  baseline: { taken: "2026-11-01T03:00:00Z", files: 1200 },
  check: {
    id: "secchk_1",
    integrity: "secint_1",
    at: "2026-11-10T03:00:00Z",
    files: 1200,
    changed: 1,
    added: 0,
    removed: 0,
    rekeyed: true,
    changes: [{ path: "/etc/ssh/sshd_config", change: "changed", what: ["mode"] }],
  },
};
