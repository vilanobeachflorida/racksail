import { parse } from "@formatjs/icu-messageformat-parser";
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { cleanup, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { MessageDescriptor } from "react-intl";
import { describe, expect, it, vi } from "vitest";
import type { Kind } from "@/app/screens/resources/kinds";
import { shellMessages } from "@/lib/i18n";
import type { ResourceContext } from "@/modules/types";
import { fakeApi, json, renderShell, renderWithProviders } from "@/test/render";
import { accountKind, changeSet } from "@/test/resources";
import { macAddress, protocolsOf, quotaShare, type Share } from "./api";
import shares from "./index";
import messagesEntry from "./messages/en.json";
import errorMessages from "./messages/errors/en.json";
import messagesRest from "./messages/rest/en.json";
import { asGigabytes, gigabytes } from "./parts";
import sharesRest from "./rest";
import SharesCard from "./screens/card";
import screenMessages from "./screens/messages/en.json";
import PoolSharesTab from "./tabs/pool";

const messages = { ...messagesEntry, ...messagesRest };

type Route = (request: Request) => Response | Promise<Response>;

const GiB = 1024 ** 3;

function kind(name: string, title: string, plural: string, prefix: string): Kind {
  return {
    name,
    module: "shares",
    title,
    plural,
    prefix,
    scope: "server",
    path: `/api/v1/shares/${plural}`,
    description: "For tests.",
    risks: { create: "low", update: "medium", delete: "high" },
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

const shareKind = {
  ...kind("shares.share", "Share", "shares", "share"),
  actions: [
    { name: "snapshot", title: "Take a snapshot", summary: "Take a snapshot now", risk: "low" },
    {
      name: "delete_snapshots",
      title: "Remove snapshots",
      summary: "Remove the share's snapshots for good",
      risk: "high",
      destructive: true,
      hasInput: true,
    },
    {
      name: "empty_recycle_bin",
      title: "Empty the recycle bin",
      summary: "Remove the files in the recycle bin",
      risk: "high",
      destructive: true,
      hasInput: true,
    },
  ],
} as unknown as Kind;
const userKind = {
  ...kind("shares.user", "Share user", "users", "shuser"),
  actions: [
    {
      name: "unlock",
      title: "Let them sign in again",
      summary: "Let a share user locked out after wrong passwords sign in again",
      risk: "low",
    },
  ],
} as unknown as Kind;
const groupKind = kind("shares.group", "Share group", "groups", "shgroup");

const family = {
  id: "shgroup_01k70000000000000000000001",
  kind: "shares.group",
  scope: { level: "server" },
  generation: 1,
  revision: 1,
  createdAt: "2026-10-01T10:00:00Z",
  updatedAt: "2026-10-01T10:00:00Z",
  spec: { name: "family" },
  status: { phase: "ready", unixGroup: "racksail-group-family", gid: 2001 },
};

const alice = {
  id: "shuser_01k70000000000000000000001",
  kind: "shares.user",
  scope: { level: "server" },
  generation: 1,
  revision: 2,
  createdAt: "2026-10-01T10:00:00Z",
  updatedAt: "2026-10-01T10:00:00Z",
  spec: {
    name: "alice",
    fullName: "Alice Liddell",
    password: "shuser_01k70000000000000000000001/password",
    groups: [family.id],
  },
  status: { phase: "ready", unixUser: "racksail-share-alice" },
};

const bob = {
  ...alice,
  id: "shuser_01k70000000000000000000002",
  spec: {
    name: "bob",
    password: "shuser_01k70000000000000000000002/password",
    disabled: true,
  },
  status: { phase: "ready", unixUser: "racksail-share-bob" },
};

const volumePath = "/mnt/racksail/tank/shares/share_01k70000000000000000000001/data";

const media = {
  id: "share_01k70000000000000000000001",
  kind: "shares.share",
  scope: { level: "server" },
  generation: 2,
  revision: 4,
  createdAt: "2026-10-01T10:00:00Z",
  updatedAt: "2026-10-20T10:00:00Z",
  spec: {
    name: "Media",
    description: "Films and music",
    quotaBytes: 100 * GiB,
    protocols: { smb: true, nfs: true },
    access: [
      { group: family.id, access: "write" },
      { user: bob.id, access: "read" },
    ],
    guest: "off",
    recycleBin: { enabled: true, keepDays: 30 },
    snapshots: { enabled: true, schedule: "daily", keep: 14 },
    nfs: { clients: [{ network: "192.168.1.0/24", squash: "all" }] },
  },
  status: {
    phase: "ready",
    observedGeneration: 2,
    path: volumePath,
    usedBytes: 92 * GiB,
    quotaWarned: true,
    smb: "\\\\nas\\Media",
    nfs: `nas:${volumePath}`,
    snapshots: [{ name: "GMT-2026.10.25-03.00.00", taken: "2026-10-25T03:00:00Z" }],
    recycleFiles: 3,
    recycleBytes: 5 * 1024 ** 2,
  },
};

const backups = {
  ...media,
  id: "share_01k70000000000000000000002",
  revision: 1,
  spec: {
    name: "Backups",
    protocols: { smb: true },
    access: [{ user: alice.id, access: "write" }],
    timeMachine: { enabled: true },
    recycleBin: { enabled: false },
    snapshots: { enabled: false },
  },
  status: {
    phase: "pending",
    message: "The share waits for its volume, which the storage module makes.",
  },
};

const tank = {
  id: "pool_01k70000000000000000000001",
  name: "tank",
  type: "btrfs",
  sizeBytes: 4000 * GiB,
  freeBytes: 1500 * GiB,
  healthy: true,
  quotas: true,
  snapshots: true,
  default: true,
};

function panel(routes: Record<string, Route> = {}) {
  const sent: { method: string; path: string; search: string; body: unknown }[] = [];
  const all: Record<string, Route> = {
    "GET /api/v1/kinds": () => json({ kinds: [shareKind, userKind, groupKind] }),
    "GET /api/v1/kinds/shares.share": () => json(shareKind),
    "GET /api/v1/shares/shares": () => json({ items: [media, backups] }),
    [`GET /api/v1/shares/shares/${media.id}`]: () => json(media),
    [`GET /api/v1/shares/shares/${backups.id}`]: () => json(backups),
    "GET /api/v1/shares/users": () => json({ items: [bob, alice] }),
    "GET /api/v1/shares/groups": () => json({ items: [family] }),
    "GET /api/v1/shares/pools": () => json({ available: true, pools: [tank] }),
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

function show(
  path: string,
  routes: Record<string, Route> = {},
  can?: (permission: string) => boolean,
) {
  const p = panel(routes);
  const { router } = renderShell({
    modules: [shares],
    messages: { ...shellMessages, ...messages },
    path,
    api: p.api,
    ...(can ? { can } : {}),
  });
  return { ...p, router };
}

const acme = {
  id: "acct_01k70000000000000000000001",
  kind: "core.account",
  scope: { level: "account", id: "acct_01k70000000000000000000001" },
  generation: 1,
  revision: 1,
  createdAt: "2026-10-01T10:00:00Z",
  updatedAt: "2026-10-01T10:00:00Z",
  spec: { name: "Acme" },
};

/** The routes of a panel whose accounts are Acme's, with Acme's own share group. */
const withAccounts: Record<string, Route> = {
  "GET /api/v1/kinds": () => json({ kinds: [shareKind, userKind, groupKind, accountKind] }),
  "GET /api/v1/core/accounts": () => json({ items: [acme] }),
  "GET /api/v1/shares/groups": () =>
    json({
      items: [
        family,
        {
          ...family,
          id: "shgroup_01k70000000000000000000002",
          scope: { level: "account", id: acme.id },
          spec: { name: "staff" },
        },
      ],
    }),
};

/** The first request sent to a path with a method, once it has been sent. */
async function request(
  sent: ReturnType<typeof panel>["sent"],
  method: string,
  path: string,
): Promise<ReturnType<typeof panel>["sent"][number]> {
  return await waitFor(() => {
    const found = sent.find((r) => r.method === method && r.path === path);
    expect(found, `${method} ${path}`).toBeDefined();
    return found as ReturnType<typeof panel>["sent"][number];
  });
}

/** Every message the module's entry names, wherever the shell shows it. */
function descriptors(): MessageDescriptor[] {
  const out: MessageDescriptor[] = [shares.name, sharesRest.description];
  for (const n of shares.nav ?? []) out.push(n.label);
  for (const r of shares.routes ?? []) out.push(r.title);
  for (const c of shares.homeCards ?? []) out.push(c.title);
  for (const s of sharesRest.settings ?? []) {
    out.push(s.title);
    if (s.description) out.push(s.description);
  }
  for (const c of sharesRest.commands ?? []) out.push(c.label);
  for (const c of sharesRest.resourceCommands ?? []) out.push(c.label);
  for (const h of sharesRest.assistantHints ?? []) out.push(h.description, ...(h.examples ?? []));
  for (const t of sharesRest.tabs ?? []) out.push(t.title);
  return out;
}

describe("the shares module", () => {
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
      expect(id.startsWith("shares."), id).toBe(true);
    }
    for (const id of Object.keys(errorMessages)) {
      expect(id.startsWith("error.shares."), id).toBe(true);
    }
    expect(Object.keys(screenMessages).filter((id) => Object.hasOwn(messages, id))).toEqual([]);
  });

  it("gives the addresses a Mac opens and reads sizes people type", () => {
    expect(macAddress("\\\\nas\\Media")).toBe("smb://nas/Media");
    expect(macAddress("\\\\nas\\Films and music")).toBe("smb://nas/Films%20and%20music");
    expect(gigabytes("1.5")).toBe(Math.round(1.5 * GiB));
    expect(gigabytes("2,5")).toBe(Math.round(2.5 * GiB));
    expect(gigabytes("")).toBeUndefined();
    expect(gigabytes("0")).toBeUndefined();
    expect(gigabytes("lots")).toBeUndefined();
    expect(asGigabytes(100 * GiB)).toBe("100");
    expect(asGigabytes(undefined)).toBe("");
    expect(protocolsOf(media.spec as Share["spec"])).toEqual(["smb", "nfs"]);
    expect(quotaShare(media as unknown as Share)).toBeCloseTo(0.92);
    expect(quotaShare(backups as unknown as Share)).toBeUndefined();
  });
});

describe("the shares list", () => {
  it("shows each share with how it is reached and how full it is", async () => {
    show("/shares");
    const link = await screen.findByRole("link", { name: /Media/ });
    expect(link).toHaveAttribute("href", `/shares/shares/${media.id}`);
    expect(within(link).getByText("Films and music")).toBeInTheDocument();
    expect(within(link).getByText("SMB")).toBeInTheDocument();
    expect(within(link).getByText("NFS")).toBeInTheDocument();
    expect(within(link).getByText("92 GiB of 100 GiB")).toBeInTheDocument();
    const other = screen.getByRole("link", { name: /Backups/ });
    expect(within(other).getByText("Time Machine")).toBeInTheDocument();
    expect(within(other).getByText("Waiting")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /Add a share/ })).toHaveAttribute(
      "href",
      "/shares/shares/new",
    );
    expect(
      within(screen.getByRole("main")).getByRole("link", { name: /Share users/ }),
    ).toHaveAttribute("href", "/shares/users");
  });

  it("says what shares are for when there are none", async () => {
    show("/shares", { "GET /api/v1/shares/shares": () => json({ items: [] }) });
    expect(await screen.findByText("No shares yet")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /Add a share/ })).toBeInTheDocument();
  });

  it("marks the shares of a suspended account", async () => {
    show("/shares", {
      "GET /api/v1/shares/shares": () =>
        json({ items: [{ ...media, status: { ...media.status, suspended: true } }, backups] }),
    });
    const link = await screen.findByRole("link", { name: /Media/ });
    expect(within(link).getByText("Suspended")).toBeInTheDocument();
    expect(
      within(screen.getByRole("link", { name: /Backups/ })).queryByText("Suspended"),
    ).not.toBeInTheDocument();
  });
});

describe("a share's screen", () => {
  it("says how to connect, who may use it, and what it keeps", async () => {
    show(`/shares/shares/${media.id}`);
    expect(await screen.findByRole("heading", { name: "Media" })).toBeInTheDocument();
    expect(screen.getByText("\\\\nas\\Media")).toBeInTheDocument();
    expect(screen.getByText("smb://nas/Media")).toBeInTheDocument();
    expect(screen.getByText(`mount -t nfs4 nas:${volumePath} /mnt/Media`)).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: "Copy the address for Windows" }),
    ).toBeInTheDocument();
    expect(await screen.findByText("Everyone in family")).toBeInTheDocument();
    expect(screen.getByText("bob")).toBeInTheDocument();
    expect(screen.getByText("Taken every day, keeping the newest 14.")).toBeInTheDocument();
    expect(screen.getByText("GMT-2026.10.25-03.00.00")).toBeInTheDocument();
    expect(screen.getByText("Files deleted over SMB stay 30 days.")).toBeInTheDocument();
    expect(screen.getByText("It holds 3 files, 5 MiB.")).toBeInTheDocument();
    expect(screen.getByText(volumePath)).toBeInTheDocument();
  });

  it("gives WebDAV's address, or its port where the panel is open when it has no name", async () => {
    const films = { ...media, spec: { ...media.spec, name: "Films and music" } };
    const reached = async (status: object) => {
      const share = { ...films, status: { ...films.status, ...status } };
      show(`/shares/shares/${media.id}`, {
        [`GET /api/v1/shares/shares/${media.id}`]: () => json(share),
      });
      const label = await screen.findByText("WebDAV");
      const address = label.parentElement?.querySelector("code")?.textContent;
      cleanup();
      return address;
    };
    expect(await reached({ webdav: "https://dav.example.com/Films%20and%20music/" })).toBe(
      "https://dav.example.com/Films%20and%20music/",
    );
    expect(await reached({ webdavPort: 62000 })).toBe(
      "https://localhost:62000/Films%20and%20music/",
    );
  });

  it("gives the group NFS clients' users need when they keep their own IDs", async () => {
    const clients = [
      { network: "192.168.1.0/24", squash: "all" },
      { network: "192.168.1.40", squash: "root" },
      { network: "10.0.0.5", squash: "none" },
    ];
    show(`/shares/shares/${media.id}`, {
      [`GET /api/v1/shares/shares/${media.id}`]: () =>
        json({
          ...media,
          spec: { ...media.spec, nfs: { clients } },
          status: { ...media.status, nfsGroupId: 1001 },
        }),
    });
    expect(
      await screen.findByText(
        "Users on 192.168.1.40 and 10.0.0.5 keep their own IDs over NFS, so only those in a group with ID 1001 there, the ID of the shares' group on the server, open the share.",
      ),
    ).toBeInTheDocument();
  });

  it("says that the server's apps may use the files of a share from an Unraid server", async () => {
    show(`/shares/shares/${media.id}`, {
      [`GET /api/v1/shares/shares/${media.id}`]: () =>
        json({ ...media, spec: { ...media.spec, openFiles: true } }),
    });
    expect(
      await screen.findByText(/^Every app on this server may read and change the files too/),
    ).toBeVisible();
  });

  it("says nothing of groups while every NFS client's users act as the guest", async () => {
    show(`/shares/shares/${media.id}`, {
      [`GET /api/v1/shares/shares/${media.id}`]: () =>
        json({ ...media, status: { ...media.status, nfsGroupId: 1001 } }),
    });
    expect(await screen.findByText(`mount -t nfs4 nas:${volumePath} /mnt/Media`)).toBeVisible();
    expect(screen.queryByText(/keep their own IDs/)).not.toBeInTheDocument();
  });

  it("takes a snapshot through the preview", async () => {
    const { sent } = show(`/shares/shares/${media.id}`, {
      [`POST /api/v1/shares/shares/${media.id}/actions/snapshot`]: () =>
        json(changeSet({ id: "chg_snapshot", title: "Take a snapshot of Media" })),
    });
    await userEvent.click(await screen.findByRole("button", { name: "Take a snapshot" }));
    const sentRequest = await request(
      sent,
      "POST",
      `/api/v1/shares/shares/${media.id}/actions/snapshot`,
    );
    expect(sentRequest.search).toContain("dryRun=true");
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
  });

  it("says what a share waits for, and offers its settings when it takes no snapshots", async () => {
    show(`/shares/shares/${backups.id}`);
    expect(
      await screen.findByText("The share waits for its volume, which the storage module makes."),
    ).toBeInTheDocument();
    expect(screen.getByText("The addresses show once the share is ready.")).toBeInTheDocument();
    expect(screen.getByText(/choose the share in Time Machine's settings/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Take a snapshot" })).not.toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Change settings" })).toHaveAttribute(
      "href",
      `/shares/shares/${backups.id}/edit`,
    );
  });

  it("says nobody reaches a share while its account is suspended", async () => {
    show(`/shares/shares/${media.id}`, {
      [`GET /api/v1/shares/shares/${media.id}`]: () =>
        json({ ...media, status: { ...media.status, suspended: true } }),
    });
    expect(await screen.findByText("The account is suspended")).toBeInTheDocument();
    expect(
      screen.getByText(
        "Nobody reaches this share, and the account's share users can't sign in, until the account is unsuspended.",
      ),
    ).toBeInTheDocument();
  });

  it("says why computers may not list the server, and still how to reach the share", async () => {
    const message =
      "The share works, but Windows computers may not list the server, since Racksail couldn't set up announcing it to them. It tries again by itself. The network is unreachable.";
    show(`/shares/shares/${media.id}`, {
      [`GET /api/v1/shares/shares/${media.id}`]: () =>
        json({
          ...media,
          status: {
            ...media.status,
            phase: "degraded",
            code: "shares.not_announced",
            params: { to: "windows", reason: { code: "", message: "The network is unreachable." } },
            message,
          },
        }),
    });
    expect(await screen.findByText("The share needs attention")).toBeInTheDocument();
    expect(screen.getByText(message)).toBeInTheDocument();
    expect(screen.getByText("\\\\nas\\Media")).toBeInTheDocument();
  });

  it("removes a snapshot once its name is typed", async () => {
    const { sent } = show(`/shares/shares/${media.id}`, {
      [`POST /api/v1/shares/shares/${media.id}/actions/delete_snapshots`]: () =>
        json(changeSet({ id: "chg_unsnap", title: "Remove a snapshot of Media", risk: "high" })),
    });
    await userEvent.click(
      await screen.findByRole("button", { name: /^Remove the snapshot taken / }),
    );
    const sentRequest = await request(
      sent,
      "POST",
      `/api/v1/shares/shares/${media.id}/actions/delete_snapshots`,
    );
    expect(sentRequest.search).toContain("dryRun=true");
    expect(sentRequest.body).toEqual({ names: ["GMT-2026.10.25-03.00.00"] });
    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("Remove the snapshot GMT-2026.10.25-03.00.00");
    await userEvent.click(await within(dialog).findByRole("button", { name: "Apply" }));
    expect(await screen.findByRole("alertdialog")).toHaveTextContent(
      "Type GMT-2026.10.25-03.00.00 to confirm",
    );
  });

  it("keeps the snapshots taken before they were turned off until they are removed", async () => {
    const kept = {
      ...media,
      spec: { ...media.spec, snapshots: { enabled: false } },
      status: {
        ...media.status,
        snapshots: [
          { name: "GMT-2026.10.24-03.00.00", taken: "2026-10-24T03:00:00Z" },
          { name: "GMT-2026.10.25-03.00.00", taken: "2026-10-25T03:00:00Z" },
        ],
      },
    };
    const { sent } = show(`/shares/shares/${media.id}`, {
      [`GET /api/v1/shares/shares/${media.id}`]: () => json(kept),
      [`POST /api/v1/shares/shares/${media.id}/actions/delete_snapshots`]: () =>
        json(changeSet({ id: "chg_unsnap", title: "Remove the snapshots of Media", risk: "high" })),
    });
    expect(
      await screen.findByText(
        "No snapshots are scheduled. The 2 taken before stay, and take space, until you remove them.",
      ),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Take a snapshot" })).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Remove all" }));
    const sentRequest = await request(
      sent,
      "POST",
      `/api/v1/shares/shares/${media.id}/actions/delete_snapshots`,
    );
    expect(sentRequest.body).toEqual({});
    expect(await screen.findByRole("dialog")).toHaveTextContent("Remove every snapshot of Media");
  });

  it("leaves the snapshots alone for those who may not remove them", async () => {
    show(
      `/shares/shares/${media.id}`,
      {},
      (permission) => permission !== "shares.share.delete_snapshots",
    );
    expect(await screen.findByText("GMT-2026.10.25-03.00.00")).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: /^Remove the snapshot taken / }),
    ).not.toBeInTheDocument();
  });
});

describe("adding a share", () => {
  it("asks for no share when making a new one", async () => {
    const { sent } = show("/shares/shares/new", {
      "GET /api/v1/shares/shares/": () => json({}, 404),
    });
    expect(await screen.findByRole("combobox", { name: "Pool" })).toHaveTextContent("tank");
    expect(sent.filter((r) => r.path === "/api/v1/shares/shares/")).toEqual([]);
  });

  it("previews the share the form describes", async () => {
    const { sent } = show("/shares/shares/new", {
      "POST /api/v1/shares/shares": () => json(changeSet({ id: "chg_new", title: "Share Media" })),
    });
    const name = await screen.findByRole("textbox", { name: "Name" });
    await userEvent.type(name, "Media");
    expect(await screen.findByRole("combobox", { name: "Pool" })).toHaveTextContent("tank");
    await userEvent.type(screen.getByRole("textbox", { name: "Quota, in GB" }), "100");
    await userEvent.click(screen.getByRole("checkbox", { name: "NFS" }));
    const review = screen.getByRole("button", { name: "Preview the share" });
    // NFS trusts machines by address, so one has to be named first.
    expect(
      screen.getByText("Name at least one address or network that may mount the share."),
    ).toBeInTheDocument();
    expect(review).toBeDisabled();
    await userEvent.click(screen.getByRole("button", { name: "Add a client" }));
    await userEvent.type(
      screen.getByRole("textbox", { name: "Address or network of client 1" }),
      "192.168.1.0/24",
    );
    await userEvent.click(screen.getByRole("button", { name: "Give someone access" }));
    await userEvent.click(screen.getByRole("combobox", { name: "Share user or group 1" }));
    await userEvent.click(await screen.findByRole("option", { name: "Group family" }));
    await userEvent.click(
      screen.getByRole("combobox", { name: "What share user or group 1 may do" }),
    );
    await userEvent.click(await screen.findByRole("option", { name: "May read and change" }));
    await userEvent.click(screen.getByRole("button", { name: "Give someone access" }));
    await userEvent.click(screen.getByRole("combobox", { name: "Share user or group 2" }));
    // Who another row names isn't offered again.
    expect(screen.queryByRole("option", { name: "Group family" })).not.toBeInTheDocument();
    await userEvent.click(await screen.findByRole("option", { name: "Alice Liddell" }));
    expect(review).toBeEnabled();
    await userEvent.click(review);
    const sentRequest = await request(sent, "POST", "/api/v1/shares/shares");
    expect(sentRequest.search).toContain("dryRun=true");
    expect(sentRequest.body).toMatchObject({
      id: expect.stringMatching(/^share_/),
      spec: {
        name: "Media",
        quotaBytes: 100 * GiB,
        protocols: { smb: true, nfs: true, webdav: false },
        guest: "off",
        access: [
          { group: family.id, access: "write" },
          { user: alice.id, access: "read" },
        ],
        recycleBin: { enabled: true, keepDays: 30 },
        snapshots: { enabled: false },
        nfs: { clients: [{ network: "192.168.1.0/24", squash: "all" }] },
      },
    });
    expect(sentRequest.body).not.toHaveProperty("scope");
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
  });

  it("says which group an NFS client's users need once they keep who they are", async () => {
    show("/shares/shares/new");
    await userEvent.type(await screen.findByRole("textbox", { name: "Name" }), "Media");
    await userEvent.click(screen.getByRole("checkbox", { name: "NFS" }));
    await userEvent.click(screen.getByRole("button", { name: "Add a client" }));
    const note = /open the share only as members of a group with the ID of the shares' group/;
    expect(screen.queryByText(note)).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("combobox", { name: "Who client 1's users act as" }));
    await userEvent.click(
      await screen.findByRole("option", { name: "Only root acts as the guest" }),
    );
    expect(screen.getByText(note)).toBeInTheDocument();
  });

  it("stops Time Machine from backing up where guests come in", async () => {
    show("/shares/shares/new");
    await userEvent.type(await screen.findByRole("textbox", { name: "Name" }), "Backups");
    await userEvent.click(screen.getByRole("switch", { name: "Time Machine" }));
    await userEvent.click(screen.getByRole("radio", { name: "Guests may read" }));
    expect(
      screen.getByText(
        "Time Machine needs SMB and a share user's sign-in, so the share can't be read-only or open to guests.",
      ),
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Preview the share" })).toBeDisabled();
    await userEvent.click(screen.getByRole("radio", { name: "Nobody without a share user" }));
    expect(screen.getByRole("button", { name: "Preview the share" })).toBeEnabled();
  });

  it("refuses a name SMB keeps for itself, and suggests one in the person's language", async () => {
    show("/shares/shares/new");
    const name = await screen.findByRole("textbox", { name: "Name" });
    expect(name).toHaveAttribute("placeholder", "Media");
    await userEvent.type(name, "homes");
    expect(await screen.findByText(/not a name SMB keeps for itself/)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Preview the share" })).toBeDisabled();
  });

  it("says to make a pool first when there is none", async () => {
    show("/shares/shares/new", {
      "GET /api/v1/shares/pools": () => json({ available: true, pools: [] }),
    });
    expect(await screen.findByText("No storage pool yet")).toBeInTheDocument();
  });

  it("changes a share from its settings, against the revision it read", async () => {
    const { sent } = show(`/shares/shares/${media.id}/edit`, {
      [`GET /api/v1/shares/shares/${media.id}`]: () =>
        json({ ...media, spec: { ...media.spec, openFiles: true } }),
      [`PUT /api/v1/shares/shares/${media.id}`]: () =>
        json(changeSet({ id: "chg_edit", title: "Change Media" })),
    });
    expect(await screen.findByRole("heading", { name: "Settings of Media" })).toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: "Name" })).toHaveValue("Media");
    expect(screen.getByRole("textbox", { name: "Address or network of client 1" })).toHaveValue(
      "192.168.1.0/24",
    );
    await userEvent.click(screen.getByRole("switch", { name: "Read-only" }));
    await userEvent.click(screen.getByRole("button", { name: "Preview the change" }));
    const sentRequest = await request(sent, "PUT", `/api/v1/shares/shares/${media.id}`);
    expect(sentRequest.search).toContain("dryRun=true");
    expect(sentRequest.body).toMatchObject({
      revision: media.revision,
      // What the form doesn't show goes back as it was.
      spec: { name: "Media", readOnly: true, quotaBytes: 100 * GiB, openFiles: true },
    });
  });

  it("says a folder taken in place takes no snapshots, and that a ZFS pool's shares do", async () => {
    const photos = {
      ...backups,
      id: "share_01k70000000000000000000003",
      spec: { name: "Photos", protocols: { smb: true }, snapshots: { enabled: false } },
      status: {
        phase: "ready",
        volume: "vol_01k70000000000000000000001",
        path: "/mnt/racksail/tank/Photos",
      },
    };
    show(`/shares/shares/${photos.id}/edit`, {
      [`GET /api/v1/shares/shares/${photos.id}`]: () => json(photos),
    });
    expect(
      await screen.findByText(
        "This share keeps its files in a folder taken in place from another server, which can't take snapshots.",
      ),
    ).toBeInTheDocument();
    expect(screen.getByRole("switch", { name: "Snapshots" })).toBeDisabled();
  });

  it("makes a share of a folder where it is, read-only for as long as its pool is", async () => {
    const old = {
      id: "pool_01k70000000000000000000003",
      name: "old",
      type: "parity",
      sizeBytes: 16000 * GiB,
      freeBytes: 2000 * GiB,
      healthy: true,
      quotas: false,
      snapshots: false,
      readOnly: true,
    };
    const folder = "/mnt/racksail/old/Movies";
    const { sent } = show(
      `/shares/shares/new?pool=${old.id}&existing=${encodeURIComponent(folder)}&name=Movies`,
      {
        "GET /api/v1/shares/pools": () => json({ available: true, pools: [tank, old] }),
        "POST /api/v1/shares/shares": () =>
          json(changeSet({ id: "chg_folder", title: "Share Movies" })),
      },
    );
    expect(await screen.findByText("Shared where it is")).toBeInTheDocument();
    expect(screen.getByText(folder)).toHaveAttribute("translate", "no");
    // Once the pools load, the form knows the folder's is read-only.
    expect(await screen.findByText(/the share is read-only until then/)).toBeInTheDocument();
    expect(screen.getByRole("textbox", { name: "Name" })).toHaveValue("Movies");
    const pool = await screen.findByRole("combobox", { name: "Pool" });
    expect(pool).toHaveTextContent("old");
    expect(pool).toBeDisabled();
    expect(screen.getByRole("textbox", { name: "Quota, in GB" })).toBeDisabled();
    const readOnly = screen.getByRole("switch", { name: "Read-only" });
    expect(readOnly).toBeChecked();
    expect(readOnly).toBeDisabled();
    expect(screen.getByRole("switch", { name: "Snapshots" })).toBeDisabled();
    expect(screen.getByText("A folder shared where it is takes no snapshots.")).toBeInTheDocument();
    expect(screen.getByRole("radio", { name: "Guests may read and change files" })).toBeDisabled();
    await userEvent.click(screen.getByRole("button", { name: "Preview the share" }));
    const sentRequest = await request(sent, "POST", "/api/v1/shares/shares");
    expect(sentRequest.body).toMatchObject({
      spec: {
        name: "Movies",
        pool: old.id,
        existing: folder,
        openFiles: true,
        readOnly: true,
        snapshots: { enabled: false },
      },
    });
    expect((sentRequest.body as { spec: object }).spec).not.toHaveProperty("quotaBytes");
    expect(sentRequest.body).not.toHaveProperty("scope");
  });

  it("keeps the folder a share is made of when its settings change", async () => {
    const movies = {
      ...backups,
      id: "share_01k70000000000000000000004",
      spec: {
        name: "Movies",
        pool: tank.id,
        existing: "/mnt/racksail/tank/Movies",
        openFiles: true,
        protocols: { smb: true },
        snapshots: { enabled: false },
      },
      status: {
        phase: "ready",
        volume: "vol_01k70000000000000000000002",
        path: "/mnt/racksail/tank/Movies",
      },
    };
    const { sent } = show(`/shares/shares/${movies.id}/edit`, {
      [`GET /api/v1/shares/shares/${movies.id}`]: () => json(movies),
      [`PUT /api/v1/shares/shares/${movies.id}`]: () =>
        json(changeSet({ id: "chg_movies", title: "Change Movies" })),
    });
    expect(await screen.findByText("Shared where it is")).toBeInTheDocument();
    expect(screen.queryByText(/the share is read-only until then/)).not.toBeInTheDocument();
    // In a writable pool it may be writable.
    const readOnly = screen.getByRole("switch", { name: "Read-only" });
    expect(readOnly).toBeEnabled();
    expect(readOnly).not.toBeChecked();
    await userEvent.type(screen.getByRole("textbox", { name: "Description" }), "Films");
    await userEvent.click(screen.getByRole("button", { name: "Preview the change" }));
    const sentRequest = await request(sent, "PUT", `/api/v1/shares/shares/${movies.id}`);
    expect(sentRequest.body).toMatchObject({
      spec: {
        name: "Movies",
        description: "Films",
        existing: "/mnt/racksail/tank/Movies",
        openFiles: true,
      },
    });
  });

  it("offers snapshots on a ZFS pool", async () => {
    const deep = { ...tank, id: "pool_01k70000000000000000000002", name: "deep", type: "zfs" };
    show("/shares/shares/new", {
      "GET /api/v1/shares/pools": () => json({ available: true, pools: [deep] }),
    });
    expect(await screen.findByRole("switch", { name: "Snapshots" })).toBeEnabled();
    expect(
      screen.getByText(
        "Read-only copies of the share on a schedule, which Windows shows as previous versions.",
      ),
    ).toBeInTheDocument();
  });
});

describe("the share users", () => {
  it("lists the people and groups that sign in to shares", async () => {
    show("/shares/users");
    expect(await screen.findByText("alice")).toBeInTheDocument();
    expect(screen.getByText("Alice Liddell")).toBeInTheDocument();
    expect(screen.getByText("bob")).toBeInTheDocument();
    expect(screen.getByText("Turned off")).toBeInTheDocument();
    expect(await screen.findByText("1 member")).toBeInTheDocument();
  });

  it("adds a share user with a password, which only the request carries", async () => {
    const { sent } = show("/shares/users", {
      "POST /api/v1/shares/users": () =>
        json(changeSet({ id: "chg_user", title: "Add the share user carol" })),
    });
    await userEvent.click(await screen.findByRole("button", { name: "Add a share user" }));
    const dialog = await screen.findByRole("dialog");
    await userEvent.type(within(dialog).getByRole("textbox", { name: "Name" }), "Carol");
    await userEvent.type(within(dialog).getByLabelText("Password"), "short");
    expect(within(dialog).getByText("Use at least 8 characters.")).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Preview the change" })).toBeDisabled();
    await userEvent.type(within(dialog).getByLabelText("Password"), " but long");
    await userEvent.type(within(dialog).getByLabelText("Repeat the password"), "short but long");
    await userEvent.click(within(dialog).getByRole("checkbox", { name: "family" }));
    await userEvent.click(within(dialog).getByRole("button", { name: "Preview the change" }));
    const sentRequest = await request(sent, "POST", "/api/v1/shares/users");
    expect(sentRequest.search).toContain("dryRun=true");
    expect(sentRequest.body).toEqual({
      spec: { name: "carol", groups: [family.id] },
      secrets: { password: "short but long" },
    });
  });

  it("opens the form that adds one from the command that adds one", async () => {
    const add = sharesRest.commands?.find((c) => c.id === "new-user");
    const navigate = vi.fn();
    void add?.run({ navigate });
    expect(navigate).toHaveBeenCalledWith("/shares/users?new=1");
    const { sent, router } = show("/shares/users?new=1", {
      "POST /api/v1/shares/users": () =>
        json(changeSet({ id: "chg_user", title: "Add the share user carol" })),
    });
    let dialog = await screen.findByRole("dialog", { name: "Add a share user" });
    // The address loses the request, so going back or reloading doesn't open
    // the form again.
    await waitFor(() => expect(router.state.location.searchStr).toBe(""));
    expect(router.state.location.pathname).toBe("/shares/users");
    await userEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
    expect(screen.getByText("alice")).toBeInTheDocument();
    // The screen's own button opens the same form, whose change is previewed
    // once it closes.
    await userEvent.click(screen.getByRole("button", { name: "Add a share user" }));
    dialog = await screen.findByRole("dialog", { name: "Add a share user" });
    await userEvent.type(within(dialog).getByRole("textbox", { name: "Name" }), "carol");
    await userEvent.type(within(dialog).getByLabelText("Password"), "a long password");
    await userEvent.type(within(dialog).getByLabelText("Repeat the password"), "a long password");
    await userEvent.click(within(dialog).getByRole("button", { name: "Preview the change" }));
    await request(sent, "POST", "/api/v1/shares/users");
    expect(await screen.findByRole("dialog", { name: /Add the share user carol/ })).toBeVisible();
  });

  it("keeps the form that adds one closed for those who may not add one", async () => {
    show("/shares/users?new=1", {}, (p) => p !== "shares.user.create");
    expect(await screen.findByText("alice")).toBeInTheDocument();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Add a share user" })).not.toBeInTheDocument();
  });

  it("refuses a password longer than the WebDAV server reads", async () => {
    show("/shares/users");
    await userEvent.click(await screen.findByRole("button", { name: "Add a share user" }));
    const dialog = await screen.findByRole("dialog");
    await userEvent.type(within(dialog).getByRole("textbox", { name: "Name" }), "dana");
    // 37 letters with accents take 74 bytes.
    const long = "é".repeat(37);
    await userEvent.type(within(dialog).getByLabelText("Password"), long);
    await userEvent.type(within(dialog).getByLabelText("Repeat the password"), long);
    expect(
      within(dialog).getByText("Use at most 72 bytes; the WebDAV server reads no more than that."),
    ).toBeInTheDocument();
    expect(within(dialog).getByRole("button", { name: "Preview the change" })).toBeDisabled();
  });

  it("sets a new password from a user's menu", async () => {
    const { sent } = show("/shares/users", {
      [`PUT /api/v1/shares/users/${alice.id}`]: () =>
        json(changeSet({ id: "chg_password", title: "Set a new password for alice" })),
    });
    await userEvent.click(await screen.findByRole("button", { name: "More for alice" }));
    await userEvent.click(await screen.findByRole("menuitem", { name: "Set a password" }));
    const dialog = await screen.findByRole("dialog", { name: "A new password for alice" });
    await userEvent.type(within(dialog).getByLabelText("Password"), "battery staple");
    await userEvent.type(within(dialog).getByLabelText("Repeat the password"), "battery stable");
    expect(within(dialog).getByText("The passwords don't match.")).toBeInTheDocument();
    await userEvent.clear(within(dialog).getByLabelText("Repeat the password"));
    await userEvent.type(within(dialog).getByLabelText("Repeat the password"), "battery staple");
    await userEvent.click(within(dialog).getByRole("button", { name: "Preview the change" }));
    const sentRequest = await request(sent, "PUT", `/api/v1/shares/users/${alice.id}`);
    expect(sentRequest.search).toContain("dryRun=true");
    expect(sentRequest.body).toEqual({
      spec: alice.spec,
      secrets: { password: "battery staple" },
      revision: alice.revision,
    });
  });

  it("says who is locked out or suspended, and lets someone locked out in again", async () => {
    const locked = { ...alice, status: { ...alice.status, lockedUntil: "2099-01-01T00:00:00Z" } };
    const dana = {
      ...alice,
      id: "shuser_01k70000000000000000000003",
      spec: { name: "dana", password: "shuser_01k70000000000000000000003/password" },
      status: { phase: "ready", unixUser: "racksail-share-dana", suspended: true },
    };
    const { sent } = show("/shares/users", {
      "GET /api/v1/shares/users": () => json({ items: [bob, locked, dana] }),
      [`POST /api/v1/shares/users/${alice.id}/actions/unlock`]: () =>
        json(changeSet({ id: "chg_unlock", title: "Let alice sign in again", risk: "low" })),
    });
    expect(await screen.findByText(/^Locked out until /)).toBeInTheDocument();
    expect(screen.getByText("Account suspended")).toBeInTheDocument();
    expect(screen.getByText("Turned off")).toBeInTheDocument();
    // Only the lockout that shows is ended from the list itself.
    await userEvent.click(screen.getByRole("button", { name: "Let them sign in again" }));
    const sentRequest = await request(
      sent,
      "POST",
      `/api/v1/shares/users/${alice.id}/actions/unlock`,
    );
    expect(sentRequest.search).toContain("dryRun=true");
    expect(await screen.findByRole("dialog")).toBeInTheDocument();
  });

  it("ends a lockout Samba keeps to itself from the user's menu", async () => {
    const { sent } = show("/shares/users", {
      [`POST /api/v1/shares/users/${alice.id}/actions/unlock`]: () =>
        json(changeSet({ id: "chg_unlock", title: "Let alice sign in again", risk: "low" })),
    });
    expect(await screen.findByText("alice")).toBeInTheDocument();
    expect(
      screen.queryByRole("button", { name: "Let them sign in again" }),
    ).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "More for alice" }));
    await userEvent.click(await screen.findByRole("menuitem", { name: "Let them sign in again" }));
    const sentRequest = await request(
      sent,
      "POST",
      `/api/v1/shares/users/${alice.id}/actions/unlock`,
    );
    expect(sentRequest.search).toContain("dryRun=true");
  });
});

describe("shares, users and groups of an account", () => {
  it("are made for the person's own account when that is all they make things for", async () => {
    const { sent } = show(
      "/shares/users",
      {
        ...withAccounts,
        "POST /api/v1/shares/users": () =>
          json(changeSet({ id: "chg_user", title: "Add the share user dana" })),
      },
      (permission) => permission !== "core.account.create",
    );
    await userEvent.click(await screen.findByRole("button", { name: "Add a share user" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).queryByRole("combobox", { name: "Belongs to" })).not.toBeInTheDocument();
    await userEvent.type(within(dialog).getByRole("textbox", { name: "Name" }), "dana");
    await userEvent.type(within(dialog).getByLabelText("Password"), "correct horse");
    await userEvent.type(within(dialog).getByLabelText("Repeat the password"), "correct horse");
    // Only the account's own groups are offered.
    expect(within(dialog).queryByRole("checkbox", { name: "family" })).not.toBeInTheDocument();
    await userEvent.click(await within(dialog).findByRole("checkbox", { name: "staff" }));
    await userEvent.click(within(dialog).getByRole("button", { name: "Preview the change" }));
    const sentRequest = await request(sent, "POST", "/api/v1/shares/users");
    expect(sentRequest.body).toEqual({
      spec: { name: "dana", groups: ["shgroup_01k70000000000000000000002"] },
      secrets: { password: "correct horse" },
      scope: { level: "account", id: acme.id },
    });
  });

  it("belong to the account an administrator chooses, which NFS doesn't reach", async () => {
    const { sent } = show("/shares/shares/new", {
      ...withAccounts,
      "POST /api/v1/shares/shares": () =>
        json(changeSet({ id: "chg_new", title: "Share Projects" })),
    });
    await userEvent.type(await screen.findByRole("textbox", { name: "Name" }), "Projects");
    expect(screen.getByRole("checkbox", { name: "NFS" })).toBeInTheDocument();
    await userEvent.click(screen.getByRole("combobox", { name: "Belongs to" }));
    await userEvent.click(await screen.findByRole("option", { name: "Acme" }));
    expect(screen.queryByRole("checkbox", { name: "NFS" })).not.toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Give someone access" }));
    await userEvent.click(screen.getByRole("combobox", { name: "Share user or group 1" }));
    expect(screen.queryByRole("option", { name: "Group family" })).not.toBeInTheDocument();
    await userEvent.click(await screen.findByRole("option", { name: "Group staff" }));
    await userEvent.click(screen.getByRole("button", { name: "Preview the share" }));
    const sentRequest = await request(sent, "POST", "/api/v1/shares/shares");
    expect(sentRequest.body).toMatchObject({
      scope: { level: "account", id: acme.id },
      spec: {
        name: "Projects",
        protocols: { smb: true, nfs: false, webdav: false },
        access: [{ group: "shgroup_01k70000000000000000000002", access: "read" }],
      },
    });
  });
});

describe("the shares settings", () => {
  const moduleKind = {
    ...kind("core.module", "Module", "modules", "mod"),
    module: "core",
    path: "/api/v1/core/modules",
  } as unknown as Kind;
  const settingsSchema = {
    type: "object",
    additionalProperties: false,
    properties: {
      workgroup: { type: "string", default: "WORKGROUP" },
      mdns: { type: "boolean", default: true },
      wsDiscovery: { type: "boolean", default: true },
      lockoutAttempts: { type: "integer", minimum: 3, maximum: 100, default: 10 },
      lockoutMinutes: { type: "integer", minimum: 1, maximum: 1440, default: 15 },
    },
  };
  const mod = {
    id: "mod_01k70000000000000000000001",
    kind: "core.module",
    scope: { level: "server" },
    generation: 1,
    revision: 3,
    createdAt: "2026-10-01T10:00:00Z",
    updatedAt: "2026-10-01T10:00:00Z",
    spec: { module: "shares", enabled: true, settings: { workgroup: "HOME" } },
    status: { phase: "ready" },
  };

  /**
   * Shows the settings to someone with the permissions can gives, or all of
   * them; what is sent to change them lands in the result's body.
   */
  function showSettings(can?: (permission: string) => boolean): { body?: unknown } {
    const sent: { body?: unknown } = {};
    const routes: Record<string, Route> = {
      "GET /api/v1/kinds": () => json({ kinds: [shareKind, userKind, groupKind, moduleKind] }),
      "GET /api/v1/modules/shares": () =>
        json({
          manifest: { id: "shares", name: "Shares", settings: settingsSchema },
          resource: mod.id,
          enabled: true,
          state: "active",
          usage: { resources: 2 },
        }),
      [`GET /api/v1/core/modules/${mod.id}`]: () => json(mod),
      [`PUT /api/v1/core/modules/${mod.id}`]: async (request) => {
        sent.body = await request.json();
        return json(
          changeSet({ id: "chg_settings", title: "Change the shares module's settings" }),
        );
      },
    };
    show("/settings/shares/general", routes, can);
    return sent;
  }

  it("show someone who may only see them every setting turned off, and why", async () => {
    showSettings((permission) => permission !== "core.module.update");
    const macs = await screen.findByRole("switch", { name: "Announce to Macs" });
    expect(
      screen.getByText("Only someone who may change modules can change these."),
    ).toBeInTheDocument();
    expect(macs).toBeChecked();
    expect(macs).toBeDisabled();
    expect(screen.getByRole("spinbutton", { name: "Lockout minutes" })).toBeDisabled();
    expect(screen.getByRole("button", { name: "Preview the change" })).toBeDisabled();
  });

  it("let someone who may change modules change them, without the note", async () => {
    showSettings();
    const macs = await screen.findByRole("switch", { name: "Announce to Macs" });
    expect(macs).toBeEnabled();
    expect(screen.getByRole("button", { name: "Preview the change" })).toBeEnabled();
    expect(
      screen.queryByText("Only someone who may change modules can change these."),
    ).not.toBeInTheDocument();
  });

  it("announce the server to Macs and Windows until someone turns that off", async () => {
    const sent = showSettings();
    const macs = await screen.findByRole("switch", { name: "Announce to Macs" });
    const windows = screen.getByRole("switch", { name: "Announce to Windows" });
    expect(macs).toBeChecked();
    expect(windows).toBeChecked();
    await userEvent.click(windows);
    await userEvent.click(screen.getByRole("button", { name: "Preview the change" }));
    await waitFor(() =>
      expect(sent.body).toEqual({
        spec: {
          module: "shares",
          enabled: true,
          settings: {
            workgroup: "HOME",
            mdns: true,
            wsDiscovery: false,
            lockoutAttempts: 10,
            lockoutMinutes: 15,
          },
        },
        revision: 3,
      }),
    );
  });

  it("lock a share user out after as many wrong passwords as they allow", async () => {
    const sent = showSettings();
    const attempts = await screen.findByRole("spinbutton", {
      name: "Wrong passwords before a lockout",
    });
    expect(attempts).toHaveValue(10);
    expect(screen.getByRole("spinbutton", { name: "Lockout minutes" })).toHaveValue(15);
    await userEvent.clear(attempts);
    await userEvent.type(attempts, "5");
    await userEvent.click(screen.getByRole("button", { name: "Preview the change" }));
    await waitFor(() =>
      expect(sent.body).toMatchObject({
        spec: { settings: { lockoutAttempts: 5, lockoutMinutes: 15 } },
      }),
    );
  });
});

describe("a storage pool's Shares tab", () => {
  it("lists the shares whose volumes are in the pool", async () => {
    const inTank = { ...media, status: { ...media.status, pool: tank.id } };
    const elsewhere = {
      ...backups,
      status: { ...backups.status, pool: "pool_01k70000000000000000000009" },
    };
    const { api } = panel({
      "GET /api/v1/shares/shares": () => json({ items: [inTank, elsewhere] }),
    });
    const pool = {
      id: tank.id,
      kind: "storage.pool",
      scope: { level: "server" },
      generation: 1,
      revision: 1,
      createdAt: "2026-10-01T10:00:00Z",
      updatedAt: "2026-10-01T10:00:00Z",
      spec: { name: "tank" },
    } as unknown as ResourceContext["resource"];
    const root = createRootRoute({
      component: () => <PoolSharesTab kind="storage.pool" resource={pool} />,
    });
    const router = createRouter({
      routeTree: root,
      history: createMemoryHistory({ initialEntries: ["/"] }),
    });
    renderWithProviders(<RouterProvider router={router} />, {
      api,
      messages: { ...shellMessages, ...messages },
    });
    const list = await screen.findByRole("list", { name: "Shares in this pool" });
    expect(within(list).getByRole("link", { name: /Media/ })).toHaveAttribute(
      "href",
      `/shares/shares/${media.id}`,
    );
    expect(within(list).queryByText("Backups")).not.toBeInTheDocument();
  });
});

describe("the shares home card", () => {
  it("sums the shares up with those that need attention first", async () => {
    const { api } = panel();
    const root = createRootRoute({ component: SharesCard });
    const router = createRouter({
      routeTree: root,
      history: createMemoryHistory({ initialEntries: ["/"] }),
    });
    renderWithProviders(<RouterProvider router={router} />, {
      api,
      messages: { ...shellMessages, ...messages },
    });
    expect(
      await screen.findByText("2 shares holding 92 GiB, 1 needs attention"),
    ).toBeInTheDocument();
    const links = screen.getAllByRole("link");
    expect(links[0]).toHaveAttribute("href", `/shares/shares/${media.id}`);
    expect(screen.getByRole("link", { name: "All shares" })).toHaveAttribute("href", "/shares");
  });
});
