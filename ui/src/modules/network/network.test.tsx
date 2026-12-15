import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it, vi } from "vitest";
import type { Kind, Resource } from "@/app/screens/resources/kinds";
import { shellMessages } from "@/lib/i18n";
import { axeTimeout, axeViolations } from "@/test/axe";
import { fakeApi, fakeLive, json, renderShell } from "@/test/render";
import { changeSet } from "@/test/resources";
import type { InboxItemView } from "../types";
import type { Ban, Inventory } from "./api";
import { networkMessages } from "./i18n";
import network from "./index";
import catalogEntry from "./messages/en.json";
import catalogRest from "./messages/rest/en.json";
import networkRest from "./rest";

const catalog = { ...catalogEntry, ...catalogRest };

const messages = { ...shellMessages, ...catalog };

/** One of the module's kinds, with what the screens read of it. */
function kind(name: string, plural: string, prefix: string, extra: Partial<Kind> = {}): Kind {
  return {
    name: `network.${name}`,
    module: "network",
    title: name,
    plural,
    prefix,
    scope: "server",
    path: `/api/v1/network/${plural}`,
    description: `The ${name} for tests.`,
    risks: { create: "high", update: "high", delete: "high" },
    actions: [],
    indexes: [],
    events: [],
    backup: { covered: true },
    ui: { titleField: "name" },
    spec: { type: "object", properties: { name: { type: "string", title: "Name" } } },
    status: { type: "object" },
    inputs: {},
    outputs: {},
    ...extra,
  } as unknown as Kind;
}

const interfaceKind = kind("interface", "interfaces", "netif", {
  spec: {
    type: "object",
    properties: {
      name: { type: "string", title: "Name" },
      type: { type: "string", title: "Type", enum: ["ethernet", "bond", "vlan"] },
    },
    required: ["name", "type"],
  },
});
const bridgeKind = kind("bridge", "bridges", "netbridge");
const settingsKind = kind("settings", "settings", "netset", { ui: { titleField: "hostname" } });
const firewallKind = kind("firewall", "firewall", "netfw", {
  ui: {},
  actions: [
    {
      name: "ban",
      title: "Ban an address",
      summary: "Ban an address for a while",
      risk: "medium",
      event: "network.firewall.banned",
      hasInput: true,
    },
    {
      name: "unban",
      title: "Lift a ban",
      summary: "Lift an address's ban",
      risk: "low",
      event: "network.firewall.unbanned",
      hasInput: true,
    },
    {
      name: "refresh_countries",
      title: "Refresh country lists",
      summary: "Download the countries' address lists again",
      risk: "low",
      event: "network.firewall.countries_refreshed",
      long: true,
    },
  ],
  inputs: {
    unban: { type: "object", properties: { address: { type: "string" } }, required: ["address"] },
  },
});
const openingKind = kind("opening", "openings", "netopen");
const addressKind = kind("address", "addresses", "netip", { ui: { titleField: "address" } });
const routeKind = kind("route", "routes", "netroute", { ui: { titleField: "gateway" } });
const kinds = [
  interfaceKind,
  bridgeKind,
  settingsKind,
  firewallKind,
  openingKind,
  addressKind,
  routeKind,
];

function resource(id: string, kindName: string, spec: unknown, status: unknown = {}): Resource {
  return {
    id,
    kind: kindName,
    scope: { level: "server" },
    spec,
    status: { phase: "ready", ...(status as object) },
    generation: 1,
    revision: 4,
    createdAt: "2026-10-18T10:00:00Z",
    updatedAt: "2026-10-18T10:00:00Z",
  } as Resource;
}

const firewall = resource(
  "netfw_01jq0000000000000000000001",
  "network.firewall",
  {
    ssh: { port: 22 },
    allow: ["198.51.100.0/24"],
    countries: ["RU"],
    bans: { ignore: ["192.0.2.7"] },
    rules: [{ name: "game", action: "accept", protocol: "tcp", ports: ["25565"] }],
  },
  {
    open: [
      { protocol: "tcp", ports: "22", source: "core", description: "SSH" },
      { protocol: "tcp", ports: "8443", source: "core", description: "The panel" },
      { protocol: "tcp", ports: "443", source: "module", module: "web", description: "Websites" },
    ],
    countries: {
      registries: ["RIPE NCC"],
      blocked: { RU: 120 },
      updatedAt: "2026-10-19T03:00:00Z",
    },
    jails: [
      { name: "ssh", maxRetry: 5, findTime: 600, banTime: 3600 },
      { name: "mail", disabled: true, maxRetry: 8, findTime: 900, banTime: 3600 },
    ],
  },
);

const settings = resource(
  "netset_01jq0000000000000000000001",
  "network.settings",
  { hostname: "sim", domain: "example.com", blocklists: ["zen.spamhaus.org"] },
  { mail: { target: "gmail-smtp-in.l.google.com:25", open: false, at: "2026-10-19T03:00:00Z" } },
);

const dedicated = resource(
  "netip_01jq0000000000000000000002",
  "network.address",
  {
    address: "203.0.113.20",
    prefix: 24,
    interface: "enp1s0",
    role: "dedicated",
    owner: "acct_01jq0000000000000000000001",
    outbound: true,
    public: "198.51.100.20",
    reverseName: "mail.example.com",
  },
  {
    present: true,
    reverseNames: ["mail.example.com."],
    listed: true,
    blocklists: [{ zone: "zen.spamhaus.org", listed: true }],
    checkedAt: "2026-10-19T03:00:00Z",
  },
);

const inventory: Inventory = {
  hostname: "sim",
  fqdn: "sim.example.com",
  interfaces: [
    { name: "lo", index: 1, type: "loopback", mtu: 65536, up: true, carrier: true },
    {
      name: "enp1s0",
      index: 2,
      type: "ether",
      mac: "52:54:00:12:34:56",
      mtu: 1500,
      up: true,
      carrier: true,
      speedMbps: 1000,
      networkFile: "/etc/systemd/network/90-installer.network",
      addresses: [
        {
          cidr: "203.0.113.10/24",
          scope: "global",
          resource: "netip_01jq0000000000000000000001",
          role: "shared",
        },
      ],
    },
  ],
  routes: [{ destination: "0.0.0.0/0", gateway: "203.0.113.1", interface: "enp1s0" }],
};

const ban: Ban = {
  address: "203.0.113.66",
  jail: "ssh",
  failures: 5,
  remaining: 3_000_000_000_000,
  until: "2026-10-19T15:00:00Z",
  bannedAt: "2026-10-19T14:00:00Z",
  reason: "5 failed sign-ins in 10 minutes",
};

type Route = (request: Request) => Response | Promise<Response>;

/** A panel with the network module's kinds and data, recording what it's sent. */
function panel(routes: Record<string, Route> = {}) {
  const sent: { method: string; path: string; search: string; body: unknown }[] = [];
  const record =
    (route: Route): Route =>
    async (request) => {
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
  const all: Record<string, Route> = {
    "GET /api/v1/kinds": () => json({ kinds }),
    ...Object.fromEntries(kinds.map((k) => [`GET /api/v1/kinds/${k.name}`, () => json(k)])),
    "GET /api/v1/network/inventory": () => json(inventory),
    "GET /api/v1/network/changes/pending": () => json({}),
    "GET /api/v1/network/bans": () => json({ bans: [ban], total: 1 }),
    "GET /api/v1/network/interfaces": () => json({ items: [] }),
    "GET /api/v1/network/bridges": () => json({ items: [] }),
    "GET /api/v1/network/settings": () => json({ items: [settings] }),
    "GET /api/v1/network/firewall": () => json({ items: [firewall] }),
    "GET /api/v1/network/openings": () => json({ items: [] }),
    "GET /api/v1/network/addresses": () => json({ items: [dedicated] }),
    "GET /api/v1/network/routes": () => json({ items: [] }),
    "GET /api/v1/events": () => json({ events: [] }),
    "GET /api/v1/jobs": () => json({ jobs: [] }),
    ...routes,
  };
  const api = fakeApi(
    Object.fromEntries(Object.entries(all).map(([key, route]) => [key, record(route)])),
  );
  return { api, sent };
}

function render(path: string, routes: Record<string, Route> = {}) {
  const { api, sent } = panel(routes);
  const result = renderShell({ modules: [network], messages, path, api });
  return { ...result, sent };
}

describe("the network screens", () => {
  it("show the interfaces as they are, and what configures them", {
    timeout: axeTimeout(1),
  }, async () => {
    const user = userEvent.setup();
    render("/network");
    expect(await screen.findByRole("heading", { level: 1, name: "Network" })).toBeInTheDocument();
    const table = await screen.findByRole("table", { name: "Interfaces now" });
    const row = within(table).getByText("enp1s0").closest("tr") as HTMLElement;
    expect(within(row).getByText("203.0.113.10/24")).toBeInTheDocument();
    expect(within(row).getByText("Shared")).toBeInTheDocument();
    expect(within(row).getByText("Connected")).toBeInTheDocument();
    expect(within(row).getByText("/etc/systemd/network/90-installer.network")).toBeInTheDocument();
    expect(within(table).queryByText("lo")).not.toBeInTheDocument();
    expect(screen.getByText("sim.example.com")).toBeInTheDocument();
    expect(await axeViolations(document.body)).toEqual([]);

    // Configuring an interface starts from what the server has.
    await user.click(within(row).getByRole("button", { name: "Configure" }));
    const dialog = await screen.findByRole("dialog", { name: "New network interface" });
    expect(await within(dialog).findByDisplayValue("enp1s0")).toBeInTheDocument();
  });

  it("count down a change waiting to be kept, and keep it", async () => {
    const user = userEvent.setup();
    const token = "a".repeat(32);
    const deadline = new Date(Date.now() + 42_000).toISOString();
    let waiting = true;
    const { sent } = render("/network", {
      "GET /api/v1/network/changes/pending": () =>
        json(waiting ? { pending: { token, deadline } } : {}),
      "POST /api/v1/network/changes/pending/confirm": () => {
        waiting = false;
        return json({ done: true });
      },
    });
    const dialog = await screen.findByRole("dialog", { name: "Keep this network change?" });
    expect(within(dialog).getByText(/^4[12] seconds$/)).toBeInTheDocument();
    expect(within(dialog).getByRole("progressbar")).toBeInTheDocument();
    await user.click(within(dialog).getByRole("button", { name: "Keep the change" }));
    await waitFor(() =>
      expect(sent).toContainEqual(
        expect.objectContaining({
          method: "POST",
          path: "/api/v1/network/changes/pending/confirm",
          body: { token },
        }),
      ),
    );
    await waitFor(() =>
      expect(screen.queryByText("A network change waits to be kept")).not.toBeInTheDocument(),
    );
  });

  it("count down a change waiting to be kept on every screen, wherever it was made", async () => {
    const token = "b".repeat(32);
    const deadline = new Date(Date.now() + 50_000).toISOString();
    let waiting = false;
    const { live, sources } = fakeLive();
    const { api } = panel({
      "GET /api/v1/network/changes/pending": () =>
        json(waiting ? { pending: { token, deadline } } : {}),
    });
    renderShell({ modules: [network], messages, path: "/events", api, live });
    await waitFor(() =>
      expect(sources.some((s) => s.url.includes("/api/v1/events/stream"))).toBe(true),
    );
    expect(
      screen.queryByRole("dialog", { name: "Keep this network change?" }),
    ).not.toBeInTheDocument();
    // A change made somewhere else, such as from the command line, waits.
    waiting = true;
    for (const source of sources.filter((s) => s.url.includes("/api/v1/events/stream"))) {
      source.open();
      source.emit("event", { type: "network.change.pending", time: new Date().toISOString() });
    }
    const dialog = await screen.findByRole("dialog", { name: "Keep this network change?" });
    expect(within(dialog).getByRole("button", { name: "Keep the change" })).toBeInTheDocument();
  });

  it("keep the countdown from those who may not keep the change", async () => {
    const token = "c".repeat(32);
    const deadline = new Date(Date.now() + 50_000).toISOString();
    const { api, sent } = panel({
      "GET /api/v1/network/changes/pending": () => json({ pending: { token, deadline } }),
    });
    renderShell({
      modules: [network],
      messages,
      path: "/events",
      api,
      can: (permission) => permission !== "network.settings.update",
    });
    await screen.findByRole("heading", { level: 1 });
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(
      screen.queryByRole("dialog", { name: "Keep this network change?" }),
    ).not.toBeInTheDocument();
    expect(sent.some((r) => r.path === "/api/v1/network/changes/pending")).toBe(false);
  });

  it("say which file shares' sign-ins banned an address", async () => {
    const smb = { ...ban, address: "192.168.1.50", jail: "smb", reason: "20 failed SMB sign-ins" };
    const webdav = {
      ...ban,
      address: "203.0.113.68",
      jail: "webdav",
      reason: "20 failed WebDAV sign-ins",
    };
    const watching = resource(firewall.id, "network.firewall", firewall.spec, {
      jails: [
        { name: "smb", maxRetry: 20, findTime: 600, banTime: 1800 },
        { name: "webdav", maxRetry: 20, findTime: 600, banTime: 3600 },
      ],
    });
    render("/network/bans", {
      "GET /api/v1/network/bans": () => json({ bans: [smb, webdav], total: 2 }),
      "GET /api/v1/network/firewall": () => json({ items: [watching] }),
    });
    const table = await screen.findByRole("table", { name: "Banned now" });
    expect(within(table).getByText("SMB sign-ins")).toBeInTheDocument();
    expect(within(table).getByText("WebDAV sign-ins")).toBeInTheDocument();
    const watchers = screen.getByRole("table", { name: "Watchers" });
    expect(within(watchers).getByText("SMB sign-ins")).toBeInTheDocument();
    expect(within(watchers).getByText("WebDAV sign-ins")).toBeInTheDocument();
  });

  it("pages through the bans", async () => {
    const user = userEvent.setup();
    const second = { ...ban, address: "203.0.113.67" };
    render("/network/bans", {
      "GET /api/v1/network/bans": (request) =>
        new URL(request.url).searchParams.get("cursor") === "page2"
          ? json({ bans: [second], total: 2 })
          : json({ bans: [ban], total: 2, next: "page2" }),
    });
    const table = await screen.findByRole("table", { name: "Banned now" });
    expect(within(table).getByText("203.0.113.66")).toBeInTheDocument();
    expect(within(table).queryByText("203.0.113.67")).not.toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Show more (1 of 2)" }));
    expect(await within(table).findByText("203.0.113.67")).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: /Show more/ })).not.toBeInTheDocument();
  });

  it("list bans, and lift one through the change's preview", {
    timeout: axeTimeout(1),
  }, async () => {
    const user = userEvent.setup();
    const preview = changeSet({
      id: "chg_unban",
      title: "Lift a ban",
      changes: [
        {
          op: "action",
          kind: "network.firewall",
          id: firewall.id,
          action: "unban",
          input: { address: ban.address },
          scope: { level: "server" },
          source: { type: "request" },
        },
      ] as never,
    });
    const { sent } = render("/network/bans", {
      [`POST /api/v1/network/firewall/${firewall.id}/actions/unban`]: () => json(preview),
    });
    const table = await screen.findByRole("table", { name: "Banned now" });
    expect(within(table).getByText("203.0.113.66")).toBeInTheDocument();
    expect(within(table).getByText("SSH sign-ins")).toBeInTheDocument();
    expect(within(table).getByText("5 failed sign-ins")).toBeInTheDocument();

    const watchers = screen.getByRole("table", { name: "Watchers" });
    expect(within(watchers).getByText("5 failures in 10 minutes")).toBeInTheDocument();
    expect(within(watchers).getByText("Off")).toBeInTheDocument();
    expect(screen.getByText("192.0.2.7")).toBeInTheDocument();
    expect(await axeViolations(document.body)).toEqual([]);

    await user.click(within(table).getByRole("button", { name: "Lift the ban on 203.0.113.66" }));
    expect(await screen.findByRole("dialog", { name: "Lift a ban" })).toBeInTheDocument();
    expect(sent).toContainEqual(
      expect.objectContaining({
        method: "POST",
        path: `/api/v1/network/firewall/${firewall.id}/actions/unban`,
        search: "?dryRun=true",
        body: { address: "203.0.113.66" },
      }),
    );
  });

  it("show an address the firewall allows and bans ignore once among those never banned", async () => {
    render("/network/bans", {
      "GET /api/v1/network/firewall": () =>
        json({
          items: [
            {
              ...firewall,
              spec: {
                ...(firewall.spec as Record<string, unknown>),
                allow: ["192.0.2.7"],
                bans: { ignore: ["192.0.2.7"] },
              },
            },
          ],
        }),
    });
    expect(await screen.findByText("192.0.2.7")).toBeInTheDocument();
    expect(screen.getAllByText("192.0.2.7")).toHaveLength(1);
  });

  it("say so when the firewall isn't there, rather than wait for it", async () => {
    render("/network/bans", { "GET /api/v1/network/firewall": () => json({ items: [] }) });
    const watchers = await screen.findByRole("region", { name: "Watchers" });
    expect(
      await within(watchers).findByText("The firewall's settings aren't there yet"),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Ban an address" })).not.toBeInTheDocument();
  });

  it("say so when the network settings aren't there, rather than wait for them", async () => {
    render("/settings/network/general", {
      "GET /api/v1/network/settings": () => json({ items: [] }),
    });
    const own = await screen.findByRole("region", { name: "Name and checks" });
    expect(
      await within(own).findByText("The network settings aren't there yet"),
    ).toBeInTheDocument();
    expect(within(own).queryByRole("button", { name: "Change" })).not.toBeInTheDocument();
  });

  it("say what the firewall lets in and why, and what it keeps out", {
    timeout: axeTimeout(1),
  }, async () => {
    render("/network/firewall");
    const open = await screen.findByRole("table", { name: "What's open" });
    const web = within(open).getByText("443/tcp").closest("tr") as HTMLElement;
    expect(within(web).getByText("The web module")).toBeInTheDocument();
    expect(within(web).getByText("Websites")).toBeInTheDocument();
    expect(within(open).getAllByText("The panel").length).toBeGreaterThan(0);
    expect(screen.getByText("Russia: 120 networks")).toBeInTheDocument();
    expect(screen.getByText("198.51.100.0/24")).toBeInTheDocument();
    const rules = screen.getByRole("table", { name: "Your rules" });
    expect(within(rules).getByText("25565/tcp")).toBeInTheDocument();
    expect(within(rules).getByText("Lets it in")).toBeInTheDocument();
    expect(await axeViolations(document.body)).toEqual([]);
  });
});

describe("the addresses and routing screens", () => {
  it("show each address's role, NAT, reverse DNS and blocklists, and check one again", async () => {
    const user = userEvent.setup();
    const { sent } = render("/network/addresses", {
      [`POST /api/v1/network/addresses/${dedicated.id}/check`]: () =>
        json({ address: "203.0.113.20", at: "2026-10-19T16:00:00Z", listed: false }),
    });
    const table = await screen.findByRole("table", { name: "Addresses" });
    const row = within(table).getByText("203.0.113.20/24").closest("tr") as HTMLElement;
    expect(within(row).getByText("Dedicated")).toBeInTheDocument();
    expect(within(row).getByText("Outbound")).toBeInTheDocument();
    expect(within(row).getByText("198.51.100.20")).toBeInTheDocument();
    expect(within(row).getByText("mail.example.com.")).toBeInTheDocument();
    expect(within(row).queryByText(/Should be/)).not.toBeInTheDocument();
    expect(within(row).getByText("Listed on zen.spamhaus.org")).toBeInTheDocument();
    expect(
      await screen.findByText(
        "Mail can't leave: gmail-smtp-in.l.google.com:25 didn't answer on port 25",
      ),
    ).toBeInTheDocument();

    await user.click(within(row).getByRole("button", { name: "Check 203.0.113.20 now" }));
    await waitFor(() =>
      expect(sent).toContainEqual(
        expect.objectContaining({
          method: "POST",
          path: `/api/v1/network/addresses/${dedicated.id}/check`,
        }),
      ),
    );
  });

  it("show the routes in use, default ones as everywhere else", async () => {
    render("/network/routing");
    const table = await screen.findByRole("table", { name: "Routes now" });
    const row = within(table).getByText("Everywhere else").closest("tr") as HTMLElement;
    expect(within(row).getByText("203.0.113.1")).toBeInTheDocument();
    expect(within(row).getByText("Main")).toBeInTheDocument();
    expect(await screen.findByText("No routes yet")).toBeInTheDocument();
  });
});

describe("the network module's entry", () => {
  it("has a screen for each part of the section", () => {
    expect(network.routes?.map((r) => r.path)).toEqual([
      "/",
      "/addresses",
      "/routing",
      "/firewall",
      "/bans",
    ]);
  });

  it("sends a change waiting to be kept to the screen that keeps it", () => {
    const navigate = vi.fn();
    const item = { code: "change_pending", source: "network" } as InboxItemView;
    const provider = networkRest.inbox?.find((p) => p.codes.includes("change_pending"));
    const [action] = provider?.actions(item) ?? [];
    void action?.run({ item, navigate });
    expect(navigate).toHaveBeenCalledWith("/network");
  });

  it("sends outgoing mail that can't leave to its check, not to the addresses", () => {
    const navigate = vi.fn();
    const item = { code: "mail_blocked", source: "network" } as InboxItemView;
    const actions = (networkRest.inbox ?? [])
      .filter((p) => p.codes.includes("mail_blocked"))
      .flatMap((p) => p.actions(item));
    expect(actions.map((a) => catalog[a.label.id as keyof typeof catalog])).toEqual([
      "Check outgoing mail",
    ]);
    void actions[0]?.run({ item, navigate });
    expect(navigate).toHaveBeenCalledWith("/network/addresses");
  });

  it("has every inbox item's words", () => {
    for (const code of ["change_pending", "rolled_back", "went_back", "listed", "mail_blocked"]) {
      expect(catalog).toHaveProperty(`network.inbox.${code}`);
      expect(catalog).toHaveProperty(`network.inbox.${code}.message`);
    }
  });

  it("loads the screens' words in every language, pseudo-locales included", async () => {
    expect(await networkMessages("en-XA")).toHaveProperty("network.bans.lift");
  });
});
