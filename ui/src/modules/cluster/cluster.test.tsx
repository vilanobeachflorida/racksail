import { parse } from "@formatjs/icu-messageformat-parser";
import { cleanup, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { MessageDescriptor } from "react-intl";
import { describe, expect, it } from "vitest";
import appScreens from "@/app/screens/messages/en.json";
import type { Kind } from "@/app/screens/resources/kinds";
import { shellMessages } from "@/lib/i18n";
import { fakeApi, fakeLive, json, renderShell } from "@/test/render";
import { accountKind, changeSet } from "@/test/resources";
import { sameRelease, share } from "./api";
import cluster from "./index";
import messagesEntry from "./messages/en.json";
import errorMessages from "./messages/errors/en.json";
import messagesRest from "./messages/rest/en.json";
import clusterRest from "./rest";
import { parseLabels } from "./screens/add";
import screenMessages from "./screens/messages/en.json";

const messages = { ...messagesEntry, ...messagesRest };

type Route = (request: Request) => Response | Promise<Response>;

const GiB = 1024 ** 3;

function kind(name: string, title: string, plural: string, prefix: string): Kind {
  return {
    name,
    module: "cluster",
    title,
    plural,
    prefix,
    scope: "server",
    path: `/api/v1/cluster/${plural}`,
    description: "For tests.",
    risks: { create: "medium", update: "medium", delete: "high" },
    actions: [],
    indexes: [],
    events: [],
    backup: { covered: true },
    ui: { titleField: "name" },
    spec: { type: "object", properties: { name: { type: "string" } } },
    status: { type: "object", properties: { phase: { type: "string" } } },
    inputs: {},
    outputs: {},
  } as unknown as Kind;
}

const serverKind = {
  ...kind("cluster.server", "Server", "servers", "srv"),
  actions: [
    { name: "refresh", title: "Check now", summary: "Read it now", risk: "low" },
    {
      name: "upgrade",
      title: "Upgrade",
      summary: "Install the panel's release",
      risk: "high",
      long: true,
    },
  ],
};
const placementKind = kind("cluster.placement", "Placement", "placement", "placement");
const moveKind = {
  ...kind("cluster.move", "Account move", "moves", "move"),
  actions: [
    { name: "sync", title: "Copy again", summary: "Copy the files again", risk: "low" },
    { name: "cutover", title: "Cut over", summary: "Run it on the new server", risk: "high" },
    { name: "finish", title: "Finish", summary: "Remove the old copy", risk: "high" },
  ],
};
const standbyKind = {
  ...kind("cluster.standby", "Standby pair", "standby-pairs", "standby"),
  actions: [
    { name: "copy", title: "Copy now", summary: "Copy it now", risk: "low" },
    {
      name: "failover",
      title: "Fail over",
      summary: "Run it on the standby",
      risk: "high",
      hasInput: true,
    },
    { name: "failback", title: "Fail back", summary: "Return it to the primary", risk: "high" },
  ],
  inputs: {
    failover: {
      type: "object",
      properties: {
        copyFirst: { type: "boolean", description: "Make one last copy first" },
      },
    },
  },
};
const panelStandbyKind = {
  ...kind("cluster.panel_standby", "Standby panel", "standby-panel", "panelstandby"),
  actions: [
    { name: "ship", title: "Ship now", summary: "Send the replica now", risk: "low", long: true },
  ],
};

const web2 = {
  id: "srv_01k70000000000000000000001",
  kind: "cluster.server",
  scope: { level: "server" },
  generation: 1,
  revision: 3,
  createdAt: "2026-11-01T10:00:00Z",
  updatedAt: "2026-11-01T10:00:00Z",
  spec: { name: "web2", address: "10.0.0.12", roles: ["web", "dns"], labels: { region: "eu" } },
  status: {
    phase: "ready",
    joinedAt: "2026-11-01T10:05:00Z",
    hostname: "web2.example.net",
    online: true,
    lastSeen: "2026-11-10T05:00:00Z",
    version: "v1.4.0",
    skew: "behind",
    arch: "amd64",
    cpu: "Xeon",
    cpus: 8,
    memoryBytes: 16 * GiB,
    memoryAvailableBytes: 12 * GiB,
    diskBytes: 1000 * 1000 ** 3,
    diskFreeBytes: 500 * 1000 ** 3,
    accounts: 4,
  },
};

const web3 = {
  ...web2,
  id: "srv_01k70000000000000000000002",
  spec: { name: "web3", roles: ["web"] },
  status: { phase: "pending", online: false, accounts: 0, tokenExpires: "2026-11-11T10:00:00Z" },
};

const hub = {
  running: true,
  address: "[::]:8444",
  join: "panel.example.net",
  fingerprint: "ab".repeat(32),
  version: "v1.5.0",
  connected: [],
};

const ranking = {
  policy: { strategy: "balanced", memoryReserve: 10, diskReserve: 15 },
  next: { server: web2.id, name: "web2", online: true, accounts: 4, eligible: true, score: 0.5 },
  servers: [
    { server: web2.id, name: "web2", online: true, accounts: 4, eligible: true, score: 0.5 },
    {
      name: "panel",
      panel: true,
      online: true,
      accounts: 0,
      eligible: false,
      score: 0,
      refusal: { code: "panel" },
    },
  ],
};

const account = "acct_01k70000000000000000000001";

const acme = {
  id: account,
  kind: "core.account",
  scope: { level: "account", id: account },
  revision: 1,
  generation: 1,
  createdAt: "2026-10-01T10:00:00Z",
  spec: { name: "Acme", slug: "acme" },
  status: { phase: "ready" },
};

const move = {
  id: "move_01k70000000000000000000001",
  kind: "cluster.move",
  scope: { level: "server" },
  generation: 1,
  revision: 4,
  createdAt: "2026-11-10T03:00:00Z",
  updatedAt: "2026-11-10T04:00:00Z",
  spec: { account, to: web2.id, ttl: 300, cutover: "manual" },
  status: {
    phase: "ready",
    stage: "ready",
    copies: 2,
    bytes: 5_000_000,
    lastCopy: "2026-11-10T04:00:00Z",
    lowered: true,
  },
};

const pair = {
  id: "standby_01k70000000000000000000001",
  kind: "cluster.standby",
  scope: { level: "server" },
  generation: 1,
  revision: 7,
  createdAt: "2026-11-10T03:00:00Z",
  updatedAt: "2026-11-10T04:00:00Z",
  spec: {
    name: "web2-standby",
    primary: web2.id,
    standby: "",
    everyMinutes: 15,
    keep: 3,
    failover: { method: "dns", automatic: true, afterMinutes: 10 },
  },
  status: {
    phase: "ready",
    state: "standing-by",
    lastCopy: "2026-11-10T04:00:00Z",
    nextCopy: "2026-11-10T04:15:00Z",
  },
};

const panelStandby = {
  id: "panelstandby_01k70000000000000000000001",
  kind: "cluster.panel_standby",
  scope: { level: "server" },
  generation: 1,
  revision: 2,
  createdAt: "2026-11-10T03:00:00Z",
  spec: { server: web2.id },
  status: { phase: "ready", shipped: "2026-11-10T04:00:00Z", keyCopied: true },
};

function panel(routes: Record<string, Route> = {}) {
  const sent: { method: string; path: string; body: unknown }[] = [];
  const base: Record<string, Route> = {
    "GET /api/v1/kinds": () =>
      json({
        kinds: [serverKind, placementKind, moveKind, standbyKind, panelStandbyKind, accountKind],
      }),
    "GET /api/v1/kinds/core.account": () => json(accountKind),
    "GET /api/v1/core/accounts": () => json({ items: [acme] }),
    "GET /api/v1/cluster/moves": () => json({ items: [] }),
    "GET /api/v1/cluster/standby-pairs": () => json({ items: [] }),
    "GET /api/v1/cluster/standby-panel": () => json({ items: [] }),
    "GET /api/v1/cluster/servers": () => json({ items: [web2, web3] }),
    [`GET /api/v1/cluster/servers/${web2.id}`]: () => json(web2),
    [`GET /api/v1/cluster/servers/${web3.id}`]: () => json(web3),
    "GET /api/v1/cluster/hub": () => json(hub),
    "GET /api/v1/cluster/placement": () => json({ items: [] }),
    "GET /api/v1/cluster/placement/ranking": () => json(ranking),
    "POST /api/v1/cluster/servers/add": (request: Request) =>
      new URL(request.url).searchParams.get("dryRun") === "true"
        ? json({
            changeSet: changeSet({ title: "Add web4 to the cluster", dryRun: true }),
            server: "srv_01k70000000000000000000009",
          })
        : json({
            changeSet: changeSet({
              title: "Add web4 to the cluster",
              dryRun: false,
              state: "applied",
            }),
            server: "srv_01k70000000000000000000009",
            token: "f".repeat(64),
            expires: "2026-11-11T10:00:00Z",
            hub: "panel.example.net",
            fingerprint: "ab".repeat(32),
            command: `sudo racksail agent join panel.example.net ${"f".repeat(64)} --fingerprint ${"ab".repeat(32)}`,
          }),
    ...routes,
  };
  const recorded: Record<string, Route> = {};
  for (const [key, route] of Object.entries(base)) {
    recorded[key] = async (request: Request) => {
      const body =
        request.method === "GET"
          ? undefined
          : await request
              .clone()
              .json()
              .catch(() => undefined);
      sent.push({ method: request.method, path: new URL(request.url).pathname, body });
      return route(request);
    };
  }
  return { api: fakeApi(recorded), sent };
}

function show(
  path: string,
  routes: Record<string, Route> = {},
  live = fakeLive(),
  states: Parameters<typeof renderShell>[0]["states"] = null,
) {
  const p = panel(routes);
  renderShell({
    modules: [cluster],
    messages: { ...shellMessages, ...appScreens, ...messages, ...errorMessages },
    path,
    api: p.api,
    live: live.live,
    states,
  });
  return { ...p, sources: live.sources };
}

/** Whether a request went to a path, by method. */
const posted = (sent: ReturnType<typeof panel>["sent"], path: string) =>
  sent.filter((r) => r.method === "POST" && r.path === path);

/** Every message the module's entry names, wherever the shell shows it. */
function descriptors(): MessageDescriptor[] {
  const out: MessageDescriptor[] = [cluster.name, clusterRest.description];
  for (const n of cluster.nav ?? []) out.push(n.label);
  for (const r of cluster.routes ?? []) out.push(r.title);
  for (const c of clusterRest.commands ?? []) out.push(c.label);
  for (const h of clusterRest.assistantHints ?? []) out.push(h.description, ...(h.examples ?? []));
  for (const c of cluster.homeCards ?? []) out.push(c.title);
  for (const p of clusterRest.settings ?? [])
    out.push(p.title, ...(p.description ? [p.description] : []));
  for (const tab of clusterRest.tabs ?? []) out.push(tab.title);
  return out;
}

describe("the multi-server module", () => {
  it("has every message its entry names in the catalog the shell loads", () => {
    const missing = descriptors()
      .map((d) => String(d.id))
      .filter((id) => !Object.hasOwn(messages, id));
    expect(missing).toEqual([]);
  });

  it("has valid catalogs under its own id, each message in one of them", () => {
    const broken: string[] = [];
    for (const [id, text] of Object.entries({ ...messages, ...screenMessages, ...errorMessages })) {
      try {
        parse(text, { requiresOtherClause: true });
      } catch (e) {
        broken.push(`${id}: ${(e as Error).message}`);
      }
    }
    expect(broken).toEqual([]);
    for (const id of [...Object.keys(messages), ...Object.keys(screenMessages)]) {
      expect(id.startsWith("cluster."), id).toBe(true);
    }
    for (const id of Object.keys(errorMessages)) {
      expect(id.startsWith("error.cluster."), id).toBe(true);
    }
    expect(Object.keys(screenMessages).filter((id) => Object.hasOwn(messages, id))).toEqual([]);
  });

  it("reads labels one per line and shares of what is free", () => {
    expect(parseLabels("region=eu\n disk = ssd \n\n")).toEqual({ region: "eu", disk: "ssd" });
    expect(parseLabels("region")).toBeNull();
    expect(parseLabels("=eu")).toBeNull();
    expect(share(1, 4)).toBe(0.25);
    expect(share(5, 4)).toBe(1);
    expect(share(1, 0)).toBeUndefined();
    expect(share(undefined, 4)).toBeUndefined();
  });
});

describe("the servers list", () => {
  it("shows each server with its health, release and room, and the hub", async () => {
    show("/cluster/servers");
    const link = await screen.findByRole("link", { name: "web2" });
    expect(link).toHaveAttribute("href", `/cluster/servers/${web2.id}`);
    const row = link.closest("tr") as HTMLElement;
    expect(within(row).getByText("Online")).toBeInTheDocument();
    expect(within(row).getByText("One release behind")).toBeInTheDocument();
    expect(within(row).getByText("75% free")).toBeInTheDocument();
    const waiting = screen.getByRole("link", { name: "web3" }).closest("tr") as HTMLElement;
    expect(within(waiting).getByText("Waiting to join")).toBeInTheDocument();
    expect(await screen.findByText("panel.example.net")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /Add a server/ })).toHaveAttribute(
      "href",
      "/cluster/servers/new",
    );
  });

  it("says how servers join when there are none", async () => {
    show("/cluster/servers", { "GET /api/v1/cluster/servers": () => json({ items: [] }) });
    expect(await screen.findByText("No other servers yet")).toBeInTheDocument();
  });

  it("upgrades the servers behind the panel's release through the preview", async () => {
    const { sent } = show("/cluster/servers", {
      [`POST /api/v1/cluster/servers/${web2.id}/actions/upgrade`]: () =>
        json(changeSet({ id: "chg_upgrade", title: "Upgrade web2" })),
    });
    await userEvent.click(await screen.findByRole("button", { name: /Upgrade 1 server in turn/ }));
    await waitFor(() => {
      const found = sent.find(
        (r) =>
          r.method === "POST" && r.path === `/api/v1/cluster/servers/${web2.id}/actions/upgrade`,
      );
      expect(found).toBeDefined();
    });
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
    expect(sameRelease("v1.5.0", "1.5.0")).toBe(true);
    expect(sameRelease("v1.4.0", "v1.5.0")).toBe(false);
    expect(sameRelease(undefined, "v1.5.0")).toBe(false);
  });
});

describe("a server's screen", () => {
  it("shows its capacity, hardware and release", async () => {
    show(`/cluster/servers/${web2.id}`);
    expect(await screen.findByRole("heading", { name: "web2" })).toBeInTheDocument();
    expect(screen.getByText("web2.example.net")).toBeInTheDocument();
    expect(screen.getByText("Xeon, 8 threads, amd64")).toBeInTheDocument();
    expect(screen.getByText("region=eu")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /Upgrade/ })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /New join token/ })).toBeNull();
  });

  it("offers a new join token to a server that hasn't joined, after its preview", async () => {
    const token = "e".repeat(64);
    const { sent } = show(`/cluster/servers/${web3.id}`, {
      [`POST /api/v1/cluster/servers/${web3.id}/token`]: (request: Request) =>
        new URL(request.url).searchParams.get("dryRun") === "true"
          ? json({ changeSet: changeSet({ title: "Give web3 a new join token" }), server: web3.id })
          : json({
              changeSet: changeSet({
                title: "Give web3 a new join token",
                dryRun: false,
                state: "applied",
              }),
              server: web3.id,
              token,
              hub: "panel.example.net",
              fingerprint: "ab".repeat(32),
              command: `sudo racksail agent join panel.example.net ${token} --fingerprint ${"ab".repeat(32)}`,
            }),
    });
    await userEvent.click(await screen.findByRole("button", { name: /New join token/ }));
    const dialog = await screen.findByRole("dialog");
    expect(screen.queryByText(/sudo racksail agent join/)).toBeNull();
    await userEvent.click(await within(dialog).findByRole("button", { name: "Apply" }));
    expect(
      await screen.findByText(/sudo racksail agent join panel.example.net e+/),
    ).toBeInTheDocument();
    // The token is made when the change applies, so it's sent again.
    expect(
      sent.filter(
        (r) => r.method === "POST" && r.path === `/api/v1/cluster/servers/${web3.id}/token`,
      ),
    ).toHaveLength(2);
  });
});

describe("adding a server", () => {
  it("previews what the form describes, then shows the command once", async () => {
    const { sent } = show("/cluster/servers/new");
    // Sent with a name it can't take and labels it can't read, it says so.
    await userEvent.type(await screen.findByLabelText(/^Name/), "web 4");
    await userEvent.type(screen.getByLabelText(/^Labels/), "region");
    await userEvent.click(screen.getByRole("button", { name: /Add and make a join token/ }));
    expect(screen.getByText("2 fields need attention.")).toBeInTheDocument();
    expect(screen.getByLabelText(/^Name/)).toHaveFocus();
    expect(sent.filter((r) => r.path === "/api/v1/cluster/servers/add")).toHaveLength(0);
    await userEvent.clear(screen.getByLabelText(/^Name/));
    await userEvent.clear(screen.getByLabelText(/^Labels/));
    await userEvent.type(screen.getByLabelText(/^Name/), "web4");
    await userEvent.type(screen.getByLabelText(/Address in the cluster/), "10.0.0.14");
    await userEvent.click(screen.getByLabelText("DNS"));
    await userEvent.type(screen.getByLabelText(/^Labels/), "region=eu");
    await userEvent.click(screen.getByRole("button", { name: /Add and make a join token/ }));
    const dialog = await screen.findByRole("dialog");
    expect(screen.queryByText(/sudo racksail agent join/)).toBeNull();
    await userEvent.click(await within(dialog).findByRole("button", { name: "Apply" }));
    expect(await screen.findByText(/sudo racksail agent join/)).toBeInTheDocument();
    const adds = sent.filter(
      (r) => r.method === "POST" && r.path === "/api/v1/cluster/servers/add",
    );
    expect(adds).toHaveLength(2);
    for (const add of adds) {
      expect(add.body).toEqual({
        name: "web4",
        address: "10.0.0.14",
        roles: ["web", "dns"],
        labels: { region: "eu" },
        hours: 24,
      });
    }
  });
});

describe("placement", () => {
  it("says where the next account goes and why other servers can't take it", async () => {
    show("/cluster/placement");
    expect(await screen.findByText("The next one goes to web2.")).toBeInTheDocument();
    expect(screen.getByText("Kept for the panel by the placement settings")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /Placement settings/ })).toHaveAttribute(
      "href",
      "/cluster/placement/new",
    );
  });
});

describe("what runs on the panel's server alone", () => {
  const apart = { ...ranking, panelOnly: ["scanning", "builder", "mail"] };

  it("says on the placement what accounts on other servers go without", async () => {
    show("/cluster/placement", { "GET /api/v1/cluster/placement/ranking": () => json(apart) });
    expect(
      await screen.findByText(
        "Accounts on servers other than the panel's own go without what runs on the panel's server alone",
      ),
    ).toBeInTheDocument();
    expect(
      screen.getByText(
        "ClamAV's malware scans: files there are scanned with the web-shell rules alone",
      ),
    ).toBeInTheDocument();
    expect(
      screen.getByText("Runtimes from the builder: sites there run on stock runtimes"),
    ).toBeInTheDocument();
    expect(screen.getByText(/^The local mail command/)).toBeInTheDocument();
    expect(screen.queryByText(/^Adminer/)).toBeNull();
  });

  it("says nothing of it while none of the modules behind it is on", async () => {
    show("/cluster/placement");
    expect(await screen.findByText("The next one goes to web2.")).toBeInTheDocument();
    expect(screen.queryByText(/go without what runs on the panel's server alone/)).toBeNull();
  });

  it("says on a server's screen what accounts there go without", async () => {
    show(`/cluster/servers/${web2.id}`, {
      "GET /api/v1/cluster/placement/ranking": () => json(apart),
    });
    expect(
      await screen.findByText("Accounts on web2 go without what runs on the panel's server alone"),
    ).toBeInTheDocument();
    expect(screen.getByText(/^The local mail command/)).toBeInTheDocument();
  });

  it("says on a database server's server that it goes without Adminer alone", async () => {
    const database = { ...web2, spec: { ...web2.spec, roles: ["database"] } };
    show(`/cluster/servers/${web2.id}`, {
      [`GET /api/v1/cluster/servers/${web2.id}`]: () => json(database),
      "GET /api/v1/cluster/placement/ranking": () =>
        json({ ...apart, panelOnly: ["scanning", "adminer", "mail"] }),
    });
    expect(
      await screen.findByText(
        "Database servers on web2 go without what runs on the panel's server alone",
      ),
    ).toBeInTheDocument();
    expect(
      screen.getByText("Adminer, which doesn't open the databases of a database server there"),
    ).toBeInTheDocument();
    expect(screen.queryByText(/^The local mail command/)).toBeNull();
  });

  it("says before a move what the account goes without on its new server", async () => {
    const user = userEvent.setup();
    const current = { ...web2, status: { ...web2.status, skew: "same" } };
    show("/cluster/moves", {
      "GET /api/v1/cluster/servers": () => json({ items: [current, web3] }),
      "GET /api/v1/cluster/placement/ranking": () => json(apart),
    });
    await user.click(await screen.findByRole("button", { name: /Move an account/ }));
    await user.click(await screen.findByRole("combobox", { name: /^Account/ }));
    await user.click(await screen.findByRole("option", { name: "Acme (acme)" }));
    await user.click(screen.getByRole("combobox", { name: /^Move to/ }));
    await user.click(await screen.findByRole("option", { name: "The panel's server" }));
    expect(screen.queryByText(/the account goes without/)).toBeNull();
    await user.click(screen.getByRole("combobox", { name: /^Move to/ }));
    await user.click(await screen.findByRole("option", { name: "web2" }));
    expect(
      await screen.findByText(
        "On web2, the account goes without what runs on the panel's server alone",
      ),
    ).toBeInTheDocument();
    expect(screen.getByText(/^ClamAV's malware scans/)).toBeInTheDocument();
  });

  it("says on an account's screen what it goes without where it runs", async () => {
    show(`/core/accounts/${account}`, {
      [`GET /api/v1/core/accounts/${account}`]: () => json({ ...acme, server: web2.id }),
      [`GET /api/v1/core/accounts/${account}/history`]: () => json({ versions: [] }),
      "GET /api/v1/operations": () => json({ operations: [] }),
      "GET /api/v1/cluster/placement/ranking": () => json(apart),
    });
    await userEvent.click(await screen.findByRole("tab", { name: "Server" }));
    expect(
      await screen.findByText(
        "On web2, the account goes without what runs on the panel's server alone",
      ),
    ).toBeInTheDocument();
  });
});

describe("placement when no server has room", () => {
  it("says which server comes closest and why it can't take one", async () => {
    show("/cluster/placement", {
      "GET /api/v1/cluster/placement/ranking": () =>
        json({
          ...ranking,
          next: undefined,
          servers: [
            { ...ranking.servers[0], eligible: false, refusal: { code: "drained" } },
            {
              server: web3.id,
              name: "web3",
              online: true,
              accounts: 40,
              eligible: false,
              score: 0,
              refusal: { code: "accounts", count: 40 },
            },
          ],
        }),
    });
    expect(await screen.findByText("No server can take a new one now")).toBeInTheDocument();
    expect(screen.getByText("web2 comes closest. Drained.")).toBeInTheDocument();
    expect(screen.getByText("Has 40 accounts, as many as it may")).toBeInTheDocument();
  });

  it("keeps the ranking current from the cluster's stream", async () => {
    const { sources } = show("/cluster/placement");
    expect(await screen.findByText("The next one goes to web2.")).toBeInTheDocument();
    const source = sources.find((s) => s.url.startsWith("/api/v1/cluster/stream"));
    expect(source).toBeDefined();
    source?.open();
    source?.emit("ranking", {
      ...ranking,
      next: { ...ranking.next, server: web3.id, name: "web3" },
    });
    expect(await screen.findByText("The next one goes to web3.")).toBeInTheDocument();
  });
});

describe("the hub", () => {
  it("says why it isn't running in the panel's words", async () => {
    show("/cluster/servers", {
      "GET /api/v1/cluster/hub": () =>
        json({
          ...hub,
          running: false,
          problem: {
            code: "cluster.hub_unavailable",
            params: { reason: "port 8444 is taken" },
            message:
              "The cluster's hub isn't running, so servers can't join or connect: port 8444 is taken.",
          },
        }),
    });
    expect(
      await screen.findByText(
        "The cluster's hub isn't running, so servers can't join or connect: port 8444 is taken.",
      ),
    ).toBeInTheDocument();
  });
});

describe("account moves", () => {
  it("shows how far each move got and cuts over through the preview", async () => {
    const { sent } = show("/cluster/moves", {
      "GET /api/v1/cluster/moves": () => json({ items: [move] }),
      [`POST /api/v1/cluster/moves/${move.id}/actions/cutover`]: () =>
        json(changeSet({ id: "chg_cutover", title: "Cut over Acme" })),
    });
    const name = await screen.findByText("Acme (acme)");
    const row = name.closest("tr") as HTMLElement;
    expect(within(row).getByText("The panel's server")).toBeInTheDocument();
    expect(within(row).getByText("web2")).toBeInTheDocument();
    expect(within(row).getByText("Ready to cut over")).toBeInTheDocument();
    expect(within(row).getByText("Waiting for you to cut it over")).toBeInTheDocument();
    expect(within(row).queryByRole("button", { name: "Finish" })).toBeNull();
    await userEvent.click(within(row).getByRole("button", { name: "Cut over" }));
    await waitFor(() =>
      expect(posted(sent, `/api/v1/cluster/moves/${move.id}/actions/cutover`)).not.toEqual([]),
    );
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
  });

  it("says nothing moves before one is started", async () => {
    show("/cluster/moves");
    expect(await screen.findByText("No account is moving")).toBeInTheDocument();
  });

  it("previews a new move before anything is copied", async () => {
    const user = userEvent.setup();
    const current = { ...web2, status: { ...web2.status, skew: "same" } };
    const behind = {
      ...web2,
      id: "srv_01k70000000000000000000004",
      spec: { ...web2.spec, name: "web4" },
    };
    const { sent } = show("/cluster/moves", {
      "GET /api/v1/cluster/servers": () => json({ items: [current, web3, behind] }),
      "POST /api/v1/cluster/moves": () =>
        json(changeSet({ id: "chg_move", title: "Move an account", dryRun: true })),
    });
    await user.click(await screen.findByRole("button", { name: /Move an account/ }));
    // Sent before anything is chosen, it says what needs attention.
    await user.click(await screen.findByRole("button", { name: "Preview the move" }));
    expect(screen.getByText("2 fields need attention.")).toBeInTheDocument();
    expect(screen.getByRole("combobox", { name: /^Account/ })).toHaveFocus();
    expect(posted(sent, "/api/v1/cluster/moves")).toHaveLength(0);
    await user.click(screen.getByRole("combobox", { name: /^Account/ }));
    await user.click(await screen.findByRole("option", { name: "Acme (acme)" }));
    await user.click(screen.getByRole("combobox", { name: /^Move to/ }));
    // web3 hasn't joined, so nothing can move there yet, and web4 runs an
    // older release than the panel.
    expect(screen.queryByRole("option", { name: "web3" })).toBeNull();
    expect(screen.queryByRole("option", { name: "web4" })).toBeNull();
    await user.click(await screen.findByRole("option", { name: "web2" }));
    await user.click(screen.getByRole("button", { name: "Preview the move" }));
    await waitFor(() => expect(posted(sent, "/api/v1/cluster/moves")).toHaveLength(1));
    expect(posted(sent, "/api/v1/cluster/moves")[0]?.body).toEqual({
      spec: { account, to: web2.id, ttl: 300, cutover: "manual" },
    });
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
  });

  it("shows on an account's screen where it runs and what moves it", async () => {
    show(`/core/accounts/${account}`, {
      [`GET /api/v1/core/accounts/${account}`]: () => json({ ...acme, server: web2.id }),
      [`GET /api/v1/core/accounts/${account}/history`]: () => json({ versions: [] }),
      "GET /api/v1/operations": () => json({ operations: [] }),
      "GET /api/v1/cluster/moves": () =>
        json({
          items: [
            { ...move, spec: { ...move.spec, to: "" }, status: { ...move.status, from: web2.id } },
          ],
        }),
    });
    await userEvent.click(await screen.findByRole("tab", { name: "Server" }));
    expect(await screen.findByText("Runs on web2.")).toBeInTheDocument();
    expect(screen.getByText("Moving to The panel's server")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Open the moves" })).toHaveAttribute(
      "href",
      "/cluster/moves",
    );
  });
});

describe("standby and failover", () => {
  it("shows each pair's copies and fails over through the preview, copying first if asked", async () => {
    const { sent } = show("/cluster/standby", {
      "GET /api/v1/kinds/cluster.standby": () => json(standbyKind),
      "GET /api/v1/cluster/standby-pairs": () => json({ items: [pair] }),
      [`POST /api/v1/cluster/standby-pairs/${pair.id}/actions/failover`]: () =>
        json(changeSet({ id: "chg_failover", title: "Fail over web2-standby" })),
    });
    const title = await screen.findByText("web2-standby");
    const card = title.closest("section") as HTMLElement;
    expect(within(card).getByText("Standing by")).toBeInTheDocument();
    expect(
      within(card).getByText("Point the accounts' DNS records at the standby"),
    ).toBeInTheDocument();
    expect(
      within(card).getByText("On its own after 10 minutes without an answer"),
    ).toBeInTheDocument();
    // Its primary keeps no database servers that replicate.
    expect(within(card).queryByText(/^Database replicas/)).toBeNull();
    expect(within(card).queryByRole("button", { name: "Fail back" })).toBeNull();
    await userEvent.click(within(card).getByRole("button", { name: "Fail over" }));
    const dialog = await screen.findByRole("dialog");
    await userEvent.click(await within(dialog).findByRole("switch", { name: "Copy first" }));
    await userEvent.click(within(dialog).getByRole("button", { name: "Preview the change" }));
    await waitFor(() =>
      expect(posted(sent, `/api/v1/cluster/standby-pairs/${pair.id}/actions/failover`)).not.toEqual(
        [],
      ),
    );
    expect(
      posted(sent, `/api/v1/cluster/standby-pairs/${pair.id}/actions/failover`)[0]?.body,
    ).toEqual({ copyFirst: true });
  });

  it("shows how the replicas of the pair's database servers stand", async () => {
    show("/cluster/standby", {
      "GET /api/v1/cluster/standby-pairs": () =>
        json({
          items: [
            {
              ...pair,
              status: {
                ...pair.status,
                replicas: [
                  { server: "dbserver_1", name: "shared", engine: "mariadb", state: "following" },
                  {
                    server: "dbserver_2",
                    name: "reports",
                    engine: "postgresql",
                    state: "following",
                    lagSeconds: 125,
                  },
                  {
                    server: "dbserver_3",
                    name: "acme-mariadb",
                    engine: "mariadb",
                    state: "broken",
                    error: "the replica isn't running",
                  },
                ],
              },
            },
            {
              ...pair,
              id: "standby_01k70000000000000000000002",
              spec: { ...pair.spec, name: "panel-standby", primary: "", standby: web3.id },
              status: {
                ...pair.status,
                replicas: [
                  {
                    server: "dbserver_4",
                    name: "mail",
                    engine: "mariadb",
                    state: "missing",
                    on: web3.id,
                  },
                ],
              },
            },
          ],
        }),
    });
    const heading = await screen.findByText("Database replicas on the panel's server");
    const card = heading.closest("section") as HTMLElement;
    expect(within(card).getByText("shared")).toBeInTheDocument();
    expect(within(card).getByText("Up to date")).toBeInTheDocument();
    expect(within(card).getByText(/^2 min.*5 sec behind$/)).toBeInTheDocument();
    expect(within(card).getAllByText("Following")).toHaveLength(2);
    expect(within(card).getByText("Stopped")).toBeInTheDocument();
    expect(within(card).getByText("the replica isn't running")).toBeInTheDocument();
    const other = (await screen.findByText("Database replicas on web3")).closest(
      "section",
    ) as HTMLElement;
    expect(within(other).getByText("Not seeded")).toBeInTheDocument();
  });

  it("offers only failing back while the standby serves", async () => {
    show("/cluster/standby", {
      "GET /api/v1/cluster/standby-pairs": () =>
        json({
          items: [
            {
              ...pair,
              status: { ...pair.status, state: "failed-over", failedOver: "2026-11-10T05:00:00Z" },
            },
          ],
        }),
    });
    expect(await screen.findByText("The standby serves the accounts")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Fail back" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Fail over" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Copy now" })).toBeNull();
    // web2, the primary, answers, and keeps what it ran for them frozen.
    expect(
      await screen.findByText(/^The primary answers\. What it ran for the accounts is frozen/),
    ).toBeInTheDocument();
  });

  it("says when what the primary still runs for the accounts couldn't be frozen", async () => {
    show("/cluster/standby", {
      "GET /api/v1/cluster/standby-pairs": () =>
        json({
          items: [
            {
              ...pair,
              status: {
                ...pair.status,
                state: "failed-over",
                failedOver: "2026-11-10T05:00:00Z",
                unfrozen: "the slice is stuck",
              },
            },
          ],
        }),
    });
    expect(
      await screen.findByText(/since freezing it there failed: the slice is stuck\./),
    ).toBeInTheDocument();
    expect(screen.queryByText(/^The primary answers\. What it ran/)).toBeNull();
  });

  it("says to fail back once the primary answers again while it doesn't", async () => {
    show("/cluster/standby", {
      "GET /api/v1/cluster/servers": () =>
        json({ items: [{ ...web2, status: { ...web2.status, online: false } }, web3] }),
      "GET /api/v1/cluster/standby-pairs": () =>
        json({
          items: [
            {
              ...pair,
              status: { ...pair.status, state: "failed-over", failedOver: "2026-11-10T05:00:00Z" },
            },
          ],
        }),
    });
    // The card names web2 once the servers are there.
    await screen.findAllByText("web2");
    expect(screen.getByText(/Fail back once the primary answers again/)).toBeInTheDocument();
    expect(screen.queryByText(/^The primary answers\. What it ran/)).toBeNull();
    expect(screen.queryByText(/^The DNS module is off/)).toBeNull();
  });

  it("says a pair doesn't fail over on its own while the standby reaches the primary", async () => {
    show("/cluster/standby", {
      "GET /api/v1/cluster/standby-pairs": () =>
        json({
          items: [
            {
              ...pair,
              status: {
                ...pair.status,
                phase: "degraded",
                down: "2026-11-10T04:05:00Z",
                reached: "2026-11-10T04:15:00Z",
              },
            },
          ],
        }),
    });
    expect(
      await screen.findByText(/^The panel doesn't reach the primary, but the standby reaches/),
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Fail over" })).toBeInTheDocument();
  });

  it("says a pair can't point records at the standby while the DNS module is off", async () => {
    const user = userEvent.setup();
    show(
      "/cluster/standby",
      {
        "GET /api/v1/cluster/standby-pairs": () =>
          json({
            items: [
              pair,
              {
                ...pair,
                id: "standby_01k70000000000000000000002",
                spec: {
                  ...pair.spec,
                  name: "web3-standby",
                  primary: web3.id,
                  failover: { method: "floating-ip", address: "addr_1", provider: "nfprov_1" },
                },
              },
            ],
          }),
      },
      fakeLive(),
      { cluster: "on", dns: "off" },
    );
    const off = /^The DNS module is off, so failing over can't point/;
    // The pair that fails over by DNS says so; the one that moves an address doesn't.
    expect(await screen.findAllByText(off)).toHaveLength(1);
    await user.click(screen.getByRole("button", { name: /Add a standby pair/ }));
    await waitFor(() => expect(screen.getAllByText(off)).toHaveLength(2));
    await user.click(screen.getByRole("combobox", { name: /^Failover/ }));
    await user.click(
      await screen.findByRole("option", { name: "Move a failover address to the standby" }),
    );
    await waitFor(() => expect(screen.getAllByText(off)).toHaveLength(1));
  });

  it("offers failing over again after a failover failed", async () => {
    show("/cluster/standby", {
      "GET /api/v1/cluster/standby-pairs": () =>
        json({
          items: [
            {
              ...pair,
              status: {
                ...pair.status,
                phase: "failed",
                state: "failing-over",
                error: "web2 didn't answer",
              },
            },
          ],
        }),
    });
    expect(await screen.findByText("web2 didn't answer")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Fail over" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Fail back" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Copy now" })).toBeNull();
  });

  it("offers failing back again after a failback stopped half way", async () => {
    show("/cluster/standby", {
      "GET /api/v1/cluster/standby-pairs": () =>
        json({
          items: [
            {
              ...pair,
              status: {
                ...pair.status,
                phase: "failed",
                state: "failing-back",
                failedOver: "2026-11-10T05:00:00Z",
                error: "web2 didn't answer",
              },
            },
          ],
        }),
    });
    expect(await screen.findByText("web2 didn't answer")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Fail back" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Fail over" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Copy now" })).toBeNull();
  });

  it("shows the standby panel's replica and the command that promotes it", async () => {
    const { sent } = show("/cluster/standby", {
      "GET /api/v1/cluster/standby-panel": () => json({ items: [panelStandby] }),
      [`POST /api/v1/cluster/standby-panel/${panelStandby.id}/actions/ship`]: () =>
        json(changeSet({ id: "chg_ship", title: "Ship the panel's replica to its standby" })),
    });
    expect(await screen.findByText("sudo racksail agent promote --yes")).toBeInTheDocument();
    expect(screen.getByText("Copied")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: /Copy the command/ })).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Ship now" }));
    await waitFor(() =>
      expect(
        posted(sent, `/api/v1/cluster/standby-panel/${panelStandby.id}/actions/ship`),
      ).not.toEqual([]),
    );
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
  });

  it("offers no Ship now once the standby panel names the server that is the panel", async () => {
    const promoted = {
      ...panelStandby,
      status: { ...panelStandby.status, phase: "degraded", promotedServer: web2.id },
    };
    show("/cluster/standby", {
      "GET /api/v1/cluster/standby-panel": () => json({ items: [promoted] }),
    });
    expect(await screen.findByText("sudo racksail agent promote --yes")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Ship now" })).toBeNull();
  });

  it("previews setting up a standby panel on a joined server", async () => {
    const user = userEvent.setup();
    const { sent } = show("/cluster/standby", {
      "POST /api/v1/cluster/standby-panel": () =>
        json(changeSet({ id: "chg_panel", title: "Set up a standby panel", dryRun: true })),
    });
    await user.click(await screen.findByRole("combobox", { name: /^Server/ }));
    await user.click(await screen.findByRole("option", { name: "web2" }));
    await user.click(screen.getByRole("button", { name: "Set up the standby panel" }));
    await waitFor(() => expect(posted(sent, "/api/v1/cluster/standby-panel")).toHaveLength(1));
    expect(posted(sent, "/api/v1/cluster/standby-panel")[0]?.body).toEqual({
      spec: { server: web2.id },
    });
  });
});

describe("adding a standby pair", () => {
  it("previews the pair the form describes, with a backups destination", async () => {
    const user = userEvent.setup();
    const destinationKind = {
      ...kind("backups.destination", "Destination", "destinations", "bkdest"),
      module: "backups",
      path: "/api/v1/backups/destinations",
    };
    const { sent } = show("/cluster/standby", {
      "GET /api/v1/kinds": () =>
        json({
          kinds: [
            serverKind,
            placementKind,
            moveKind,
            standbyKind,
            panelStandbyKind,
            destinationKind,
          ],
        }),
      "GET /api/v1/backups/destinations": () =>
        json({
          items: [
            {
              id: "bkdest_01k70000000000000000000001",
              kind: "backups.destination",
              scope: { level: "server" },
              revision: 1,
              generation: 1,
              createdAt: "2026-11-01T10:00:00Z",
              spec: { name: "offsite", type: "sftp" },
              status: { phase: "ready" },
            },
          ],
        }),
      "POST /api/v1/cluster/standby-pairs": () =>
        json(
          changeSet({ id: "chg_pair", title: "Add the standby pair web-standby", dryRun: true }),
        ),
    });
    await user.click(await screen.findByRole("button", { name: /Add a standby pair/ }));
    await user.type(await screen.findByRole("textbox", { name: /^Name/ }), "web-standby");
    await user.click(screen.getByRole("combobox", { name: /^Standby/ }));
    await user.click(await screen.findByRole("option", { name: "web2" }));
    await user.click(await screen.findByRole("combobox", { name: /^Backups also go to/ }));
    await user.click(await screen.findByRole("option", { name: "offsite" }));
    await user.click(screen.getByRole("button", { name: "Preview the pair" }));
    await waitFor(() => expect(posted(sent, "/api/v1/cluster/standby-pairs")).toHaveLength(1));
    expect(posted(sent, "/api/v1/cluster/standby-pairs")[0]?.body).toEqual({
      spec: {
        name: "web-standby",
        standby: web2.id,
        everyMinutes: 15,
        keep: 3,
        destination: "bkdest_01k70000000000000000000001",
        failover: { method: "dns" },
      },
    });
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
  });
});

describe("the home card", () => {
  it("counts the servers that answer and what waits for someone", async () => {
    show("/", {
      "GET /api/v1/cluster/moves": () => json({ items: [move] }),
    });
    const card = await screen.findByRole("region", { name: "Cluster" });
    expect(await within(card).findByText("1 of 1 server answer")).toBeInTheDocument();
    expect(within(card).getByText("1 move waits for you")).toBeInTheDocument();
  });

  it("loads the module's words for it and none of the panel's screens'", async () => {
    const { queryClient } = renderShell({
      modules: [cluster],
      messages: { ...shellMessages, ...messages, ...errorMessages },
      path: "/",
      api: panel({}).api,
      live: fakeLive().live,
    });
    const card = await screen.findByRole("region", { name: "Cluster" });
    expect(await within(card).findByText("1 of 1 server answer")).toBeInTheDocument();
    const cache = queryClient.getQueryCache();
    expect(cache.findAll({ queryKey: ["cluster", "messages"] })).not.toHaveLength(0);
    expect(cache.findAll({ queryKey: ["screen-messages", "screens"] })).toHaveLength(0);
  });

  it("says what failed, with a way to try again, when the servers can't load", async () => {
    let failing = true;
    show("/", {
      "GET /api/v1/cluster/servers": () =>
        failing
          ? json({ type: "about:blank", status: 500, code: "core.internal", detail: "Down." }, 500)
          : json({ items: [web2, web3] }),
    });
    const card = await screen.findByRole("region", { name: "Cluster" });
    expect(
      await within(card).findByText("The cluster's servers couldn't load"),
    ).toBeInTheDocument();
    failing = false;
    await userEvent.click(within(card).getByRole("button", { name: "Try again" }));
    expect(await within(card).findByText("1 of 1 server answer")).toBeInTheDocument();
  });

  it("names the list that didn't load, or says some didn't", async () => {
    const down = () =>
      json({ type: "about:blank", status: 500, code: "core.internal", detail: "Down." }, 500);
    const cases: [Record<string, Route>, string][] = [
      [{ "GET /api/v1/cluster/moves": down }, "The moves between servers couldn't load"],
      [{ "GET /api/v1/cluster/standby-pairs": down }, "The standby pairs couldn't load"],
      [
        { "GET /api/v1/cluster/moves": down, "GET /api/v1/cluster/standby-pairs": down },
        "Some of the cluster's state couldn't load",
      ],
    ];
    for (const [routes, title] of cases) {
      show("/", routes);
      const card = await screen.findByRole("region", { name: "Cluster" });
      expect(await within(card).findByText(title)).toBeInTheDocument();
      expect(within(card).queryByText("The cluster's servers couldn't load")).toBeNull();
      cleanup();
    }
  });
});
