import { parse } from "@formatjs/icu-messageformat-parser";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { MessageDescriptor } from "react-intl";
import { describe, expect, it } from "vitest";
import appScreens from "@/app/screens/messages/en.json";
import type { Kind } from "@/app/screens/resources/kinds";
import { shellMessages } from "@/lib/i18n";
import { fakeApi, json, renderShell } from "@/test/render";
import { changeSet } from "@/test/resources";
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
      reason: "the placement settings keep accounts off the panel's own server",
    },
  ],
};

function panel(routes: Record<string, Route> = {}) {
  const sent: { method: string; path: string; body: unknown }[] = [];
  const base: Record<string, Route> = {
    "GET /api/v1/kinds": () => json({ kinds: [serverKind, placementKind] }),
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

function show(path: string, routes: Record<string, Route> = {}) {
  const p = panel(routes);
  renderShell({
    modules: [cluster],
    messages: { ...shellMessages, ...appScreens, ...messages },
    path,
    api: p.api,
  });
  return p;
}

/** Every message the module's entry names, wherever the shell shows it. */
function descriptors(): MessageDescriptor[] {
  const out: MessageDescriptor[] = [cluster.name, clusterRest.description];
  for (const n of cluster.nav ?? []) out.push(n.label);
  for (const r of cluster.routes ?? []) out.push(r.title);
  for (const c of clusterRest.commands ?? []) out.push(c.label);
  for (const h of clusterRest.assistantHints ?? []) out.push(h.description, ...(h.examples ?? []));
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
    await userEvent.type(await screen.findByLabelText(/^Name/), "web4");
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
    expect(
      screen.getByText("the placement settings keep accounts off the panel's own server"),
    ).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /Placement settings/ })).toHaveAttribute(
      "href",
      "/cluster/placement/new",
    );
  });
});
