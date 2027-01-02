import { parse } from "@formatjs/icu-messageformat-parser";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { describe, expect, it } from "vitest";
import appErrors from "@/app/messages/errors/en.json";
import type { Kind, Resource } from "@/app/screens/resources/kinds";
import { shellMessages } from "@/lib/i18n";
import { fakeApi, json, renderShell, renderWithProviders } from "@/test/render";
import { changeSet } from "@/test/resources";
import { redundancy, usableBytes } from "./data";
import { shareNameFor } from "./folders";
import storage from "./index";
import catalogEntry from "./messages/en.json";
import catalogRest from "./messages/rest/en.json";
import OwnerVolumesTab from "./owner-tab";
import storageRest from "./rest";
import screenCatalog from "./screens/messages/en.json";

const catalog = { ...catalogEntry, ...catalogRest };

const messages = { ...shellMessages, ...appErrors, ...catalog };

function kind(name: string, plural: string, title: string, titleField: string): Kind {
  return {
    name,
    module: "storage",
    title,
    plural,
    description: `${title}s for tests.`,
    prefix: plural.slice(0, 4),
    scope: "server",
    path: `/api/v1/storage/${plural}`,
    risks: { create: "high", update: "medium", delete: "high" },
    actions: [],
    indexes: [],
    events: [],
    backup: { covered: false },
    ui: { titleField },
    spec: { type: "object", properties: {} },
    status: { type: "object", properties: {} },
    inputs: {},
    outputs: {},
  } as unknown as Kind;
}

const moduleKind = {
  ...kind("core.module", "modules", "Module", "module"),
  module: "core",
  path: "/api/v1/core/modules",
} as Kind;

const kinds = [
  moduleKind,
  kind("storage.pool", "pools", "Pool", "name"),
  kind("storage.disk", "disks", "Disk", "label"),
  kind("storage.volume", "volumes", "Volume", "name"),
  kind("storage.settings", "settings", "Storage settings", ""),
];

function resource(id: string, kindName: string, spec: unknown, status: unknown): Resource {
  return {
    id,
    kind: kindName,
    scope: { level: "server" },
    generation: 1,
    revision: 3,
    createdAt: "2026-10-01T10:00:00Z",
    updatedAt: "2026-10-18T10:00:00Z",
    spec,
    status,
  } as Resource;
}

const pool = resource(
  "pool_1",
  "storage.pool",
  {
    name: "media",
    type: "mdadm",
    layout: "raid1",
    fileSystem: "xfs",
    disks: [
      { serial: "H0001", role: "data" },
      { serial: "H0002", role: "data" },
    ],
  },
  {
    phase: "degraded",
    health: "degraded",
    problems: ["degraded", "disks_missing"],
    mounted: true,
    mount: "/mnt/racksail/media",
    redundancy: 1,
    sizeBytes: 4e12,
    usedBytes: 1e12,
    freeBytes: 3e12,
    devices: [
      { serial: "H0001", role: "data", present: true, state: "online", sizeBytes: 4e12 },
      { serial: "H0002", role: "data", present: false, state: "missing" },
    ],
  },
);

const failing = resource(
  "disk_1",
  "storage.disk",
  { serial: "H0001", label: "Bay 1" },
  {
    present: true,
    health: "failing",
    problems: ["smart_failed", "reallocated_sectors"],
    temperatureC: 41,
    rotational: true,
    pool: "pool_1",
  },
);

const inventory = {
  secureBoot: true,
  candidates: [],
  disks: [
    {
      name: "sda",
      path: "/dev/sda",
      serial: "H0001",
      model: "SIM HDD",
      sizeBytes: 4e12,
      rotational: true,
      removable: false,
      system: false,
      available: false,
      blank: false,
      pool: "pool_1",
      poolName: "media",
      disk: "disk_1",
    },
    {
      name: "sdc",
      path: "/dev/sdc",
      serial: "N0001",
      model: "SIM HDD",
      sizeBytes: 4e12,
      rotational: true,
      removable: false,
      system: false,
      available: true,
      blank: true,
    },
  ],
};

const zfs = {
  module: "mod_storage",
  allowed: false,
  installed: false,
  loaded: false,
  secureBoot: true,
  pools: [],
  importable: [],
  steps: [
    { id: "allow", done: false, needed: true },
    { id: "install", done: false, needed: true },
    { id: "enroll", done: false, needed: true },
    { id: "reboot", done: false, needed: true },
  ],
};

/** A parity pool of two data disks and a parity disk, with its parity as given. */
function parityPool(parity: Record<string, unknown>, more: Record<string, unknown> = {}): Resource {
  const errors = (parity.errors as number | undefined) ?? 0;
  const problem = parity.unreadable ? "parity_unreadable" : errors > 0 ? "parity_errors" : null;
  return resource(
    "pool_3",
    "storage.pool",
    {
      name: "array",
      type: "parity",
      fileSystem: "xfs",
      disks: [
        { serial: "H0003", role: "data", slot: "disk1" },
        { serial: "H0004", role: "data", slot: "disk2" },
        { serial: "P0001", role: "parity", slot: "parity1" },
      ],
      ...more,
    },
    {
      phase: problem ? "degraded" : "ready",
      health: problem ? "degraded" : "healthy",
      problems: problem ? [problem] : [],
      mounted: true,
      mount: "/mnt/racksail/array",
      redundancy: 1,
      parityBuilt: true,
      parity: {
        sync: "idle",
        scrub: "idle",
        repair: "idle",
        synced: true,
        built: true,
        errors: 0,
        scrubbedPercent: 40,
        oldestScrubDays: 12,
        ...parity,
      },
      devices: [],
    },
  );
}

type Route = (request: Request) => Response | Promise<Response>;

function api(extra: Record<string, Route> = {}) {
  return fakeApi({
    "GET /api/v1/kinds": () => json({ kinds }),
    "GET /api/v1/storage/pools": () => json({ items: [pool] }),
    "GET /api/v1/storage/pools/pool_1": () => json(pool),
    "GET /api/v1/storage/pools/pool_1/folders": () =>
      json({ mount: "/mnt/racksail/media", mounted: true, folders: [] }),
    "GET /api/v1/storage/disks": () => json({ items: [failing] }),
    "GET /api/v1/storage/volumes": () => json({ items: [] }),
    "GET /api/v1/storage/settings": () => json({ items: [] }),
    "GET /api/v1/storage/inventory": () => json(inventory),
    "GET /api/v1/storage/zfs": () => json(zfs),
    "GET /api/v1/core/modules/mod_storage": () =>
      json(
        resource(
          "mod_storage",
          "core.module",
          { module: "storage", enabled: true },
          { phase: "ready" },
        ),
      ),
    ...extra,
  });
}

describe("the storage screens", () => {
  it("put what needs attention first on the overview", async () => {
    renderShell({ modules: [storage], messages, path: "/storage", api: api() });
    expect(await screen.findByText("The disk Bay 1 is failing")).toBeInTheDocument();
    expect(screen.getByText("The pool media is degraded")).toBeInTheDocument();
    expect(screen.getByText("The disk says it is failing.")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "media" })).toHaveAttribute(
      "href",
      "/storage/pools/pool_1",
    );
    // The failing disk comes before the degraded pool.
    const alerts = screen.getAllByRole("alert").map((a) => a.textContent ?? "");
    expect(alerts.findIndex((t) => t.includes("Bay 1"))).toBeLessThan(
      alerts.findIndex((t) => t.includes("media")),
    );
  });

  it("say that a health attribute that warns of failure reached its limit in the past", async () => {
    const warned = resource(
      "disk_2",
      "storage.disk",
      { serial: "H0003", label: "Bay 3" },
      {
        present: true,
        health: "warning",
        problems: ["attribute_failed_in_past"],
        temperatureC: 24,
        rotational: true,
      },
    );
    renderShell({
      modules: [storage],
      messages,
      path: "/storage",
      api: api({ "GET /api/v1/storage/disks": () => json({ items: [warned] }) }),
    });
    expect(await screen.findByText("The disk Bay 3 needs attention")).toBeInTheDocument();
    expect(
      screen.getByText("A health attribute that warns of failure reached its limit in the past."),
    ).toBeInTheDocument();
  });

  it("filter the pools with tabs whose panel is the list", async () => {
    const user = userEvent.setup();
    renderShell({ modules: [storage], messages, path: "/storage/pools", api: api() });
    const all = await screen.findByRole("tab", { selected: true });
    const panel = document.getElementById(all.getAttribute("aria-controls") ?? "");
    expect(panel).toHaveAttribute("role", "tabpanel");
    expect(within(panel as HTMLElement).getByText("media")).toBeInTheDocument();

    await user.click(screen.getByRole("tab", { name: /ZFS/ }));
    const zfs = screen.getByRole("tab", { selected: true });
    const filtered = document.getElementById(zfs.getAttribute("aria-controls") ?? "");
    expect(filtered).toHaveAttribute("role", "tabpanel");
    expect(filtered).not.toHaveTextContent("media");
  });

  it("list every disk, and watch one through a preview", async () => {
    let body: unknown;
    let url = "";
    const user = userEvent.setup();
    renderShell({
      modules: [storage],
      messages,
      path: "/storage/disks",
      api: api({
        "POST /api/v1/storage/disks": async (request) => {
          url = request.url;
          body = await request.json();
          return json(changeSet({ id: "chg_watch", title: "Watch the disk N0001", risk: "low" }));
        },
      }),
    });
    const row = (await screen.findByText("N0001")).closest("tr") as HTMLElement;
    expect(within(row).getByText("Unused and empty")).toBeInTheDocument();
    await user.click(within(row).getByRole("button", { name: "Watch" }));
    await waitFor(() =>
      expect(body).toEqual({ spec: { serial: "N0001" }, scope: { level: "server" } }),
    );
    expect(new URL(url).searchParams.get("dryRun")).toBe("true");
    expect(await screen.findByRole("dialog")).toHaveTextContent("Watch the disk N0001");
  });

  it("replace a missing disk only once the new disk's serial is typed", async () => {
    let body: unknown;
    const user = userEvent.setup();
    renderShell({
      modules: [storage],
      messages,
      path: "/storage/pools/pool_1",
      api: api({
        "POST /api/v1/storage/pools/pool_1/actions/replace_disk": async (request) => {
          body = await request.json();
          return json(
            changeSet({
              id: "chg_replace",
              title: "Replace H0002 in media",
              risk: "high",
              effects: [
                {
                  type: "storage",
                  action: "array-add",
                  target: "/dev/md/media",
                  detail: "/dev/disk/by-id/ata-SIM_HDD_N0001",
                  destructive: true,
                },
              ],
              changes: [
                {
                  op: "action",
                  action: "replace_disk",
                  kind: "storage.pool",
                  id: "pool_1",
                  scope: { level: "server" },
                  source: { type: "request" },
                },
              ],
            }),
          );
        },
      }),
    });
    expect(await screen.findByText("This pool is degraded")).toBeInTheDocument();
    expect(screen.getByText(/Replace the disk that failed or went missing/)).toBeInTheDocument();
    const row = screen.getByText("H0002").closest("tr") as HTMLElement;
    expect(within(row).getByText("Missing")).toBeInTheDocument();
    await user.click(within(row).getByRole("button", { name: "Replace" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("Everything on N0001 is destroyed");
    await user.click(within(dialog).getByRole("button", { name: "Preview the change" }));
    await waitFor(() => expect(body).toEqual({ serial: "H0002", with: "N0001", confirm: "N0001" }));
    await user.click(
      await within(await screen.findByRole("dialog")).findByRole("button", { name: "Apply" }),
    );
    const confirm = await screen.findByRole("alertdialog", { name: "Replace H0002 in media?" });
    const apply = within(confirm).getByRole("button", { name: "Replace H0002 in media" });
    expect(apply).toBeDisabled();
    await user.type(within(confirm).getByRole("textbox"), "N0001");
    expect(apply).toBeEnabled();
  });

  it("offer no disk of a two-disk mirror to take out", async () => {
    renderShell({ modules: [storage], messages, path: "/storage/pools/pool_1", api: api() });
    expect(await screen.findByText("This pool is degraded")).toBeInTheDocument();
    const row = screen.getByRole("link", { name: "Bay 1" }).closest("tr") as HTMLElement;
    expect(within(row).getByRole("button", { name: "Replace" })).toBeInTheDocument();
    expect(within(row).queryByRole("button", { name: "Take out" })).toBeNull();
  });

  it("take a disk out of a pool only once the pool's name is typed", async () => {
    let body: unknown;
    const user = userEvent.setup();
    // A three-way mirror keeps two disks without one of them.
    const { spec, status } = pool as unknown as {
      spec: { disks: object[] };
      status: { devices: object[] };
    };
    const third = {
      serial: "M0003",
      role: "data",
      present: true,
      state: "online",
      sizeBytes: 4e12,
    };
    const threeWay = resource(
      "pool_1",
      "storage.pool",
      { ...spec, disks: [...spec.disks, { serial: "M0003", role: "data" }] },
      { ...status, devices: [...status.devices, third] },
    );
    renderShell({
      modules: [storage],
      messages,
      path: "/storage/pools/pool_1",
      api: api({
        "GET /api/v1/storage/pools": () => json({ items: [threeWay] }),
        "GET /api/v1/storage/pools/pool_1": () => json(threeWay),
        "POST /api/v1/storage/pools/pool_1/actions/remove_disk": async (request) => {
          body = await request.json();
          return json(
            changeSet({
              id: "chg_remove",
              title: "Take H0002 out of media",
              risk: "high",
              changes: [
                {
                  op: "action",
                  action: "remove_disk",
                  kind: "storage.pool",
                  id: "pool_1",
                  scope: { level: "server" },
                  source: { type: "request" },
                },
              ],
            }),
          );
        },
      }),
    });
    expect(await screen.findByText("This pool is degraded")).toBeInTheDocument();
    // A missing disk is replaced, not taken out.
    const missing = screen.getByText("H0002").closest("tr") as HTMLElement;
    expect(within(missing).queryByRole("button", { name: "Take out" })).toBeNull();
    const row = screen.getByRole("link", { name: "Bay 1" }).closest("tr") as HTMLElement;
    await user.click(within(row).getByRole("button", { name: "Take out" }));
    expect(await screen.findByRole("dialog")).toHaveTextContent(
      "The mirror keeps its data on its other disks, with one copy fewer.",
    );
    await waitFor(() => expect(body).toEqual({ serial: "H0001", confirm: "media" }));
    await user.click(
      await within(await screen.findByRole("dialog")).findByRole("button", { name: "Apply" }),
    );
    const confirm = await screen.findByRole("alertdialog", { name: "Take H0002 out of media?" });
    const apply = within(confirm).getByRole("button", { name: "Take H0002 out of media" });
    expect(apply).toBeDisabled();
    await user.type(within(confirm).getByRole("textbox"), "media");
    expect(apply).toBeEnabled();
  });

  it("change the disks of an encrypted pool taken in, which encrypts those that join", async () => {
    let body: unknown;
    const user = userEvent.setup();
    const cache = resource(
      "pool_1",
      "storage.pool",
      {
        name: "cache",
        type: "btrfs",
        layout: "raid1",
        import: { source: "btrfs" },
        encryptionKey: "secret:pool_1/encryptionKey",
        disks: [
          { serial: "H0001", role: "data", partition: 1, encrypted: true },
          { serial: "H0002", role: "data", partition: 1, encrypted: true },
          { serial: "H0003", role: "data", encrypted: true, joined: true },
        ],
      },
      {
        phase: "ready",
        health: "healthy",
        mounted: true,
        mount: "/mnt/racksail/cache",
        redundancy: 1,
        devices: ["H0001", "H0002", "H0003"].map((serial) => ({
          serial,
          role: "data",
          present: true,
          state: "online",
        })),
      },
    );
    renderShell({
      modules: [storage],
      messages,
      path: "/storage/pools/pool_1",
      api: api({
        "GET /api/v1/storage/pools": () => json({ items: [cache] }),
        "GET /api/v1/storage/pools/pool_1": () => json(cache),
        "POST /api/v1/storage/pools/pool_1/actions/add_disk": async (request) => {
          body = await request.json();
          return json(
            changeSet({
              id: "chg_add",
              title: "Add N0001 to cache",
              risk: "high",
              changes: [
                {
                  op: "action",
                  action: "add_disk",
                  kind: "storage.pool",
                  id: "pool_1",
                  scope: { level: "server" },
                  source: { type: "request" },
                },
              ],
            }),
          );
        },
      }),
    });
    const row = (await screen.findByRole("link", { name: "Bay 1" })).closest("tr") as HTMLElement;
    expect(within(row).getByRole("button", { name: "Replace" })).toBeInTheDocument();
    expect(within(row).getByRole("button", { name: "Take out" })).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Add a disk" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("The disk is encrypted with the pool's key");
    await user.click(within(dialog).getByRole("button", { name: "Preview the change" }));
    await waitFor(() => expect(body).toMatchObject({ serial: "N0001" }));
  });

  it("make a parity pool only once its name is typed after the preview", async () => {
    let body: unknown;
    const user = userEvent.setup();
    const blank = inventory.disks[1] as (typeof inventory.disks)[number];
    renderShell({
      modules: [storage],
      messages,
      path: "/storage/pools/new",
      api: api({
        "GET /api/v1/storage/inventory": () =>
          json({
            ...inventory,
            disks: [
              ...inventory.disks,
              { ...blank, name: "sdd", path: "/dev/sdd", serial: "N0002", sizeBytes: 8e12 },
            ],
          }),
        "POST /api/v1/storage/pools": async (request) => {
          body = await request.json();
          return json(
            changeSet({
              id: "chg_pool",
              title: "Create the pool vault",
              risk: "high",
              effects: [
                {
                  type: "storage",
                  action: "format",
                  target: "/dev/disk/by-id/N0001",
                  destructive: true,
                },
              ],
              changes: [
                {
                  op: "create",
                  kind: "storage.pool",
                  id: "pool_2",
                  scope: { level: "server" },
                  source: { type: "request" },
                  after: { name: "vault" },
                },
              ],
            }),
          );
        },
      }),
    });
    await user.click(await screen.findByRole("radio", { name: /Parity pool/ }));
    await user.click(screen.getByRole("checkbox", { name: /N0001/ }));
    await user.click(screen.getByRole("checkbox", { name: /N0002/ }));
    const role = screen.getByRole("radiogroup", { name: "What the disk N0002 is for" });
    await user.click(within(role).getByRole("radio", { name: "Parity" }));
    await user.type(screen.getByRole("textbox", { name: "Name" }), "vault");
    expect(screen.getByText("Everything on the chosen disks is destroyed")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Preview the change" }));
    await waitFor(() =>
      expect(body).toEqual({
        spec: {
          name: "vault",
          type: "parity",
          fileSystem: "xfs",
          disks: [
            { serial: "N0001", role: "data" },
            { serial: "N0002", role: "parity" },
          ],
        },
        scope: { level: "server" },
        confirm: "vault",
      }),
    );
    await user.click(
      await within(await screen.findByRole("dialog")).findByRole("button", { name: "Apply" }),
    );
    const confirm = await screen.findByRole("alertdialog", { name: "Create the pool vault?" });
    const create = within(confirm).getByRole("button", { name: "Create the pool vault" });
    expect(create).toBeDisabled();
    await user.type(within(confirm).getByRole("textbox"), "vault");
    expect(create).toBeEnabled();
  });

  it("name disks by their model, and suggest a name no pool has for them", async () => {
    const disk = (serial: string, model: string, transport: string, rotational: boolean) => ({
      name: serial.toLowerCase(),
      path: `/dev/${serial.toLowerCase()}`,
      model,
      serial,
      transport,
      rotational,
      sizeBytes: 1e12,
      available: true,
      blank: false,
      removable: false,
      system: false,
      partitions: [],
    });
    const found = (serial: string) => ({
      source: "disk",
      fsType: "xfs",
      state: "complete",
      members: [
        {
          serial,
          device: `/dev/disk/by-id/${serial}-part1`,
          partition: 1,
          fsType: "xfs",
          sizeBytes: 1e12,
        },
      ],
    });
    const user = userEvent.setup();
    renderShell({
      modules: [storage],
      messages,
      path: "/storage/import",
      api: api({
        "GET /api/v1/storage/inventory": () =>
          json({
            ...inventory,
            disks: [
              disk("S0001", "Quick 990", "nvme", false),
              disk("A0001", "Big Red", "sata", true),
            ],
            candidates: [found("S0001"), found("A0001")],
          }),
        "GET /api/v1/storage/pools": () =>
          json({
            items: [
              pool,
              { ...pool, id: "pool_2", spec: { ...(pool.spec as object), name: "cache" } },
            ],
          }),
      }),
    });
    const quick = await screen.findByRole("checkbox", { name: /Quick 990.*NVMe.*S0001/ });
    const big = screen.getByRole("checkbox", { name: /Big Red.*HDD.*A0001/ });
    const suggested = async (button: string) => {
      await user.click(screen.getByRole("button", { name: button }));
      const dialog = await screen.findByRole("dialog");
      const name = within(dialog).getByLabelText("Name").getAttribute("value");
      await user.keyboard("{Escape}");
      await waitFor(() => expect(screen.queryByRole("dialog")).not.toBeInTheDocument());
      return name;
    };
    // Solid-state disks were a cache, which is a name another pool has here.
    await user.click(quick);
    expect(await suggested("Take in a disk")).toBe("cache2");
    await user.click(big);
    expect(await suggested("Take in 2 disks")).toBe("array");
  });

  it("take in encrypted disks only with their key, which goes as the pool's secret", async () => {
    let body: unknown;
    const user = userEvent.setup();
    renderShell({
      modules: [storage],
      messages,
      path: "/storage/import",
      api: api({
        "GET /api/v1/storage/inventory": () =>
          json({
            ...inventory,
            candidates: [
              {
                source: "disk",
                fsType: "crypto_LUKS",
                encrypted: true,
                state: "complete",
                members: [
                  {
                    serial: "U0001",
                    device: "/dev/disk/by-id/ata-SIM_HDD_U0001-part1",
                    partition: 1,
                    fsType: "crypto_LUKS",
                    sizeBytes: 8e12,
                  },
                ],
              },
            ],
          }),
        "POST /api/v1/storage/pools": async (request) => {
          body = await request.json();
          return json(
            changeSet({
              id: "chg_array",
              title: "Create the pool array",
              risk: "high",
              changes: [
                {
                  op: "create",
                  kind: "storage.pool",
                  id: "pool_2",
                  scope: { level: "server" },
                  source: { type: "request" },
                  after: { name: "array" },
                },
              ],
            }),
          );
        },
      }),
    });
    await user.click(await screen.findByRole("checkbox", { name: /U0001/ }));
    expect(screen.getByText("8 TB, encrypted")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Take in a disk" }));
    const dialog = await screen.findByRole("dialog");
    const preview = within(dialog).getByRole("button", { name: "Preview the change" });
    // Without the key, it says so and goes to it rather than sending.
    await user.click(preview);
    expect(within(dialog).getByText("One field needs attention.")).toBeInTheDocument();
    expect(
      within(dialog).getByText("Enter the passphrase, or choose its key file."),
    ).toBeInTheDocument();
    expect(within(dialog).getByLabelText("Key")).toHaveFocus();
    expect(body).toBeUndefined();
    await user.type(within(dialog).getByLabelText("Key"), "old server passphrase");
    await user.click(preview);
    await waitFor(() =>
      expect(body).toEqual({
        spec: {
          name: "array",
          type: "parity",
          fileSystem: "xfs",
          disks: [
            {
              serial: "U0001",
              role: "data",
              slot: "disk1",
              partition: 1,
              encrypted: true,
              fileSystem: "xfs",
            },
          ],
          import: { source: "disks" },
          readOnly: true,
        },
        scope: { level: "server" },
        secrets: { encryptionKey: btoa("old server passphrase") },
      }),
    );
  });

  it("say when the last change to a pool didn't go through, and why", async () => {
    const stuck = resource(
      "pool_2",
      "storage.pool",
      {
        name: "array",
        type: "parity",
        fileSystem: "xfs",
        disks: [{ serial: "U0001", role: "data", slot: "disk1" }],
        import: { source: "disks" },
      },
      {
        phase: "failed",
        health: "healthy",
        code: "agent.mount_in_use",
        message: "in English",
        params: { mount: "/mnt/racksail/array", programs: "bash (4711)" },
        mounted: true,
        mount: "/mnt/racksail/array",
        redundancy: 0,
        sizeBytes: 8e12,
        usedBytes: 1e12,
        freeBytes: 7e12,
        devices: [],
      },
    );
    const why =
      "/mnt/racksail/array is still in use, so it can't be mounted another way: bash (4711). Close what uses it and try again, or restart the server.";
    const routes = {
      "GET /api/v1/storage/pools": () => json({ items: [pool, stuck] }),
      "GET /api/v1/storage/pools/pool_2": () => json(stuck),
    };
    const overview = renderShell({
      modules: [storage],
      messages,
      path: "/storage",
      api: api(routes),
    });
    expect(
      await screen.findByText("The last change to the pool array didn't go through"),
    ).toBeInTheDocument();
    expect(screen.getByText(why)).toBeInTheDocument();
    overview.unmount();
    renderShell({
      modules: [storage],
      messages,
      path: "/storage/pools/pool_2",
      api: api(routes),
    });
    expect(
      await screen.findByText("The last change to this pool didn't go through"),
    ).toBeInTheDocument();
    expect(screen.getByText(why)).toBeInTheDocument();
    expect(
      screen.getByText("Racksail tries again by itself, the next time within 15 minutes."),
    ).toBeInTheDocument();
  });

  it("say what a cache a parity pool no longer uses still holds, and offer to move it", async () => {
    const draining = resource(
      "pool_2",
      "storage.pool",
      {
        name: "archive",
        type: "parity",
        fileSystem: "xfs",
        disks: [
          { serial: "H0003", role: "data", slot: "disk1" },
          { serial: "P0001", role: "parity", slot: "parity1" },
        ],
      },
      {
        phase: "ready",
        health: "healthy",
        problems: ["cache_draining"],
        mounted: true,
        mount: "/mnt/racksail/archive",
        redundancy: 1,
        sizeBytes: 4e12,
        usedBytes: 1e12,
        freeBytes: 3e12,
        mover: "running",
        draining: ["/mnt/racksail/fast/.cache/archive"],
        devices: [],
      },
    );
    const routes = {
      "GET /api/v1/storage/pools": () => json({ items: [pool, draining] }),
      "GET /api/v1/storage/pools/pool_2": () => json(draining),
    };
    const overview = renderShell({
      modules: [storage],
      messages,
      path: "/storage",
      api: api(routes),
    });
    expect(
      await screen.findByText(
        "The pool archive still has files on a cache it no longer uses, which the mover moves onto its disks",
      ),
    ).toBeInTheDocument();
    overview.unmount();
    const page = renderShell({
      modules: [storage],
      messages,
      path: "/storage/pools/pool_2",
      api: api(routes),
    });
    expect(
      await screen.findByText(/Some of the pool's files are still on a cache it no longer uses/),
    ).toBeInTheDocument();
    expect(
      screen.getByText("No cache: files go straight to the pool's disks."),
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Run the mover now" })).toBeInTheDocument();
    page.unmount();
    renderShell({ modules: [storage], messages, path: "/storage/cache", api: api(routes) });
    const card = (await screen.findByRole("link", { name: "archive" })).closest(
      "[data-slot=card]",
    ) as HTMLElement;
    expect(
      within(card).getByText(/Some of the pool's files are still on a cache it no longer uses/),
    ).toBeInTheDocument();
  });

  it("say that a new parity doesn't protect anything before it is complete", async () => {
    const taken = (built: boolean) =>
      resource(
        "pool_2",
        "storage.pool",
        {
          name: "archive",
          type: "parity",
          fileSystem: "xfs",
          disks: [
            { serial: "H0003", role: "data", slot: "disk1" },
            { serial: "P0001", role: "parity", slot: "parity1" },
          ],
        },
        {
          phase: "ready",
          health: "healthy",
          mounted: true,
          mount: "/mnt/racksail/archive",
          redundancy: 1,
          parityBuilt: built,
          sizeBytes: 4e12,
          usedBytes: 1e12,
          freeBytes: 3e12,
          devices: [],
        },
      );
    for (const built of [false, true]) {
      const page = renderShell({
        modules: [storage],
        messages,
        path: "/storage/pools/pool_2",
        api: api({ "GET /api/v1/storage/pools/pool_2": () => json(taken(built)) }),
      });
      expect(
        await screen.findByText(
          built
            ? "One parity disk: the files of one failed disk can be rebuilt"
            : "Parity isn't complete yet. Until it is, a disk that fails loses its own files.",
        ),
      ).toBeInTheDocument();
      page.unmount();
    }
  });

  it("warn when a cache a parity pool no longer uses can't be read in full", async () => {
    const unread = resource(
      "pool_2",
      "storage.pool",
      {
        name: "archive",
        type: "parity",
        fileSystem: "xfs",
        disks: [
          { serial: "H0003", role: "data", slot: "disk1" },
          { serial: "P0001", role: "parity", slot: "parity1" },
        ],
      },
      {
        phase: "degraded",
        health: "degraded",
        problems: ["cache_draining", "cache_unreadable"],
        mounted: true,
        mount: "/mnt/racksail/archive",
        redundancy: 1,
        mover: "idle",
        draining: ["/mnt/racksail/fast/.cache/archive"],
        unread: ["/mnt/racksail/fast/.cache/archive"],
        devices: [],
      },
    );
    renderShell({
      modules: [storage],
      messages,
      path: "/storage/pools/pool_2",
      api: api({
        "GET /api/v1/storage/pools": () => json({ items: [unread] }),
        "GET /api/v1/storage/pools/pool_2": () => json(unread),
      }),
    });
    expect(
      (await screen.findAllByText(/A cache it no longer uses couldn't be read in full/)).length,
    ).toBeGreaterThan(0);
    expect(
      screen.queryByText(/Some of the pool's files are still on a cache it no longer uses/),
    ).not.toBeInTheDocument();
  });

  it("say a parity pool's first build had no room, without sending anyone to replace a disk", async () => {
    const full = resource(
      "pool_3",
      "storage.pool",
      {
        name: "array",
        type: "parity",
        fileSystem: "xfs",
        disks: [
          { serial: "H0003", role: "data", slot: "disk1" },
          { serial: "P0001", role: "parity", slot: "parity1" },
        ],
      },
      {
        phase: "degraded",
        health: "degraded",
        problems: ["parity_full"],
        mounted: true,
        mount: "/mnt/racksail/array",
        redundancy: 1,
        parity: {
          sync: "failed",
          scrub: "idle",
          synced: false,
          built: false,
          full: true,
          errors: 0,
          scrubbedPercent: 0,
          oldestScrubDays: 0,
        },
        devices: [],
      },
    );
    renderShell({
      modules: [storage],
      messages,
      path: "/storage/pools/pool_3",
      api: api({
        "GET /api/v1/storage/pools": () => json({ items: [full] }),
        "GET /api/v1/storage/pools/pool_3": () => json(full),
      }),
    });
    expect(await screen.findByText("This pool is degraded")).toBeInTheDocument();
    expect(
      screen.getByText(/The parity disks have no room for the parity of all the files/),
    ).toBeInTheDocument();
    expect(screen.queryByText(/Replace the disk that failed/)).not.toBeInTheDocument();
    expect(
      screen.getByText(
        "Parity isn't complete yet. Until it is, a disk that fails loses its own files.",
      ),
    ).toBeInTheDocument();
    expect(screen.getByText("Not yet")).toBeInTheDocument();
  });

  it("say when a parity pool's scrub had nothing old enough to check", async () => {
    const at = (scrubbedPercent: number) => {
      const pool = parityPool({ scrubbedPercent });
      pool.status = {
        ...(pool.status as Record<string, unknown>),
        scrub: { finished: "2026-10-26T02:10:00Z" },
      };
      return api({
        "GET /api/v1/storage/pools": () => json({ items: [pool] }),
        "GET /api/v1/storage/pools/pool_3": () => json(pool),
      });
    };
    const path = "/storage/pools/pool_3";
    const { unmount } = renderShell({ modules: [storage], messages, path, api: at(0) });
    expect(
      await screen.findByText(
        /had nothing to check yet: a scrub passes over what was written or checked within the last 10 days\./,
      ),
    ).toBeInTheDocument();
    expect(screen.queryByText(/with no errors/)).toBeNull();
    unmount();
    renderShell({ modules: [storage], messages, path, api: at(8) });
    expect(await screen.findByText(/The last scrub finished .*, with no errors\./)).toBeVisible();
  });

  it("list the files a parity pool's scrub found damaged, and repair them through a preview", async () => {
    const sent: { dryRun: string | null; body: string }[] = [];
    let applied = false;
    const user = userEvent.setup();
    const damaged = parityPool({
      errors: 3,
      damaged: {
        checked: "2026-12-20T05:00:00Z",
        blocks: 3,
        files: {
          count: 3,
          files: [
            { disk: "disk1", path: "films/night.mkv" },
            { disk: "disk2", path: "photos/2025/beach.jpg" },
          ],
        },
      },
    });
    const repair = changeSet({
      id: "chg_repair",
      title: "Repair the damaged files of array",
      changes: [
        {
          op: "action",
          action: "repair",
          kind: "storage.pool",
          id: "pool_3",
          scope: { level: "server" },
          source: { type: "request" },
        },
      ],
    });
    renderShell({
      modules: [storage],
      messages,
      path: "/storage/pools/pool_3",
      api: api({
        "GET /api/v1/storage/pools": () => json({ items: [damaged] }),
        "GET /api/v1/storage/pools/pool_3": () => json(damaged),
        "POST /api/v1/storage/pools/pool_3/actions/repair": async (request) => {
          sent.push({
            dryRun: new URL(request.url).searchParams.get("dryRun"),
            body: await request.text(),
          });
          return json(repair);
        },
        "POST /api/v1/changesets/chg_repair/apply": () => {
          applied = true;
          return json({ ...repair, state: "applying", dryRun: false, job: "job_repair" });
        },
        "GET /api/v1/jobs/job_repair": () =>
          json({
            id: "job_repair",
            type: "storage.repair",
            state: "succeeded",
            title: "Repair the damaged files of the pool array",
            progress: { done: 1000, total: 1000, message: "Repaired 1 file, rewriting 2 blocks" },
          }),
        "GET /api/v1/jobs/job_repair/logs": () =>
          json({
            lines: [
              {
                seq: 1,
                time: "2026-12-21T05:00:00Z",
                level: "INFO",
                message: "repaired 1 file, rewriting 2 blocks from parity",
              },
              {
                seq: 2,
                time: "2026-12-21T05:00:00Z",
                level: "WARN",
                message:
                  "photos/2025/beach.jpg on disk2 couldn't be repaired, so it was renamed photos/2025/beach.jpg.unrecoverable; restore it from a backup",
              },
            ],
          }),
      }),
    });
    expect(await screen.findByText("films/night.mkv")).toBeInTheDocument();
    expect(screen.getByText("photos/2025/beach.jpg")).toBeInTheDocument();
    expect(screen.getByText("And one more file")).toBeInTheDocument();
    expect(
      screen.getByText(/^SnapRAID found damaged blocks in 3 files when it checked them/),
    ).toBeInTheDocument();
    expect(
      screen.getByText(
        "SnapRAID found damaged blocks. The pool's page lists the files they belong to, and Repair damaged files there rewrites them from parity.",
      ),
    ).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Repair damaged files" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent("Repair the damaged files of array");
    expect(dialog).toHaveTextContent(
      "A file the parity can't give back is renamed with .unrecoverable added to its name",
    );
    await waitFor(() => expect(sent).toEqual([{ dryRun: "true", body: "" }]));
    await user.click(
      await within(await screen.findByRole("dialog")).findByRole("button", { name: "Apply" }),
    );
    await waitFor(() => expect(applied).toBe(true));
    // The dialog follows the repair's job to what it repaired and what it
    // couldn't.
    const log = await within(await screen.findByRole("dialog")).findByRole("log");
    expect(
      await within(log).findByText("repaired 1 file, rewriting 2 blocks from parity"),
    ).toBeInTheDocument();
    expect(within(log).getByText(/photos\/2025\/beach\.jpg\.unrecoverable/)).toBeInTheDocument();
    expect(sent).toHaveLength(1);
  });

  it("show how far what runs on a pool is, and how long it still takes", async () => {
    const show = (parity: Record<string, unknown>, status: Record<string, unknown> = {}) => {
      const pool = parityPool(parity);
      pool.status = { ...(pool.status as Record<string, unknown>), ...status };
      return renderShell({
        modules: [storage],
        messages,
        path: "/storage/pools/pool_3",
        api: api({
          "GET /api/v1/storage/pools": () => json({ items: [pool] }),
          "GET /api/v1/storage/pools/pool_3": () => json(pool),
        }),
      });
    };
    const usable = "The pool stays usable meanwhile.";
    for (const [parity, status, bar, value, says] of [
      [
        {
          sync: "running",
          building: true,
          built: false,
          synced: false,
          progress: { run: "sync", percent: 12, minutesLeft: 1471 },
        },
        { parityBuilt: false },
        "Building the parity",
        "12",
        `12% done, about 25 hours left. ${usable}`,
      ],
      [
        { sync: "running", progress: { run: "sync", percent: 40, minutesLeft: 45 } },
        {},
        "Bringing the parity up to date",
        "40",
        `40% done, about 45 minutes left. ${usable}`,
      ],
      // SnapRAID hasn't said how far it is, or checks what the sync found.
      [{ sync: "running" }, {}, "Bringing the parity up to date", null, usable],
      [
        { sync: "running", progress: { run: "check", percent: 5 } },
        {},
        "Bringing the parity up to date",
        null,
        usable,
      ],
      [
        { scrub: "running", progress: { run: "scrub", percent: 7, minutesLeft: 119 } },
        { scrub: { running: true, percent: 7 } },
        "Scrub",
        "7",
        "7% done, about 119 minutes left.",
      ],
      [
        { repair: "running", errors: 3, progress: { run: "check", percent: 80 } },
        {},
        "Damaged files",
        "80",
        "80% done. It's checking the blocks again now.",
      ],
      [
        { rebuilding: ["disk1"], progress: { run: "fix", percent: 63, minutesLeft: 300 } },
        { rebuild: { action: "fix", percent: 63 } },
        "Rebuilding a disk's files from parity",
        "63",
        `63% done, about 5 hours left. ${usable}`,
      ],
      [
        {},
        { rebuild: { action: "balance" } },
        "Rewriting the pool in its new layout",
        null,
        usable,
      ],
    ] as const) {
      const page = show(parity, status);
      const progress = await screen.findByRole("progressbar", { name: bar });
      expect(progress.getAttribute("aria-valuenow")).toBe(value);
      expect(screen.getByText(says)).toBeInTheDocument();
      page.unmount();
    }
  });

  it("say how a parity pool's last repair went, and offer no repair while one runs or before a sync", async () => {
    const renamed = {
      count: 1,
      files: [{ disk: "disk2", path: "photos/2025/beach.jpg" }],
    };
    const show = (parity: Record<string, unknown>) =>
      renderShell({
        modules: [storage],
        messages,
        path: "/storage/pools/pool_3",
        api: api({
          "GET /api/v1/storage/pools": () => json({ items: [parityPool(parity)] }),
          "GET /api/v1/storage/pools/pool_3": () => json(parityPool(parity)),
        }),
      });

    let page = show({ errors: 3, repair: "running" });
    expect(await screen.findByText(/^A repair is running/)).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Repair damaged files" })).toBeNull();
    page.unmount();

    // The renamed file's block stays marked until a sync takes it for
    // deleted, and a repair before then is held back.
    const finished = "2026-12-21T05:00:00Z";
    page = show({
      errors: 1,
      repair: "idle",
      damaged: { checked: finished, blocks: 0, files: { count: 0 } },
      repaired: {
        finished,
        fixed: 2,
        recovered: { count: 1, files: [{ disk: "disk1", path: "films/night.mkv" }] },
        unrecoverable: renamed,
        left: 0,
      },
    });
    expect(await screen.findByText(/^The last repair finished/)).toHaveTextContent(
      "It repaired a file, rewriting 2 blocks from parity.",
    );
    expect(screen.getByText("A file couldn't be repaired")).toBeInTheDocument();
    expect(screen.getByText("photos/2025/beach.jpg.unrecoverable")).toBeInTheDocument();
    expect(
      screen.getByText(/^SnapRAID still marks a block damaged after the last repair/),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Repair damaged files" })).toBeNull();
    page.unmount();

    // A scrub that found damage since offers the repair again.
    show({
      errors: 2,
      repair: "idle",
      damaged: {
        checked: "2026-12-22T05:00:00Z",
        blocks: 1,
        files: { count: 1, files: [{ disk: "disk1", path: "films/day.mkv" }] },
      },
      repaired: {
        finished,
        fixed: 2,
        recovered: { count: 1 },
        unrecoverable: renamed,
        left: 0,
      },
    });
    expect(await screen.findByText("films/day.mkv")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Repair damaged files" })).toBeInTheDocument();
  });

  it("say what a parity pool's scrub does, which repairs nothing", async () => {
    const user = userEvent.setup();
    const ok = parityPool({ errors: 0 });
    renderShell({
      modules: [storage],
      messages,
      path: "/storage/pools/pool_3",
      api: api({
        "GET /api/v1/storage/pools": () => json({ items: [ok] }),
        "GET /api/v1/storage/pools/pool_3": () => json(ok),
        "POST /api/v1/storage/pools/pool_3/actions/scrub": () =>
          json(changeSet({ id: "chg_scrub", title: "Scrub array" })),
      }),
    });
    await user.click(await screen.findByRole("button", { name: "Scrub now" }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog).toHaveTextContent(
      "Reads part of the pool's data back and checks it against its parity, in the background. It repairs nothing",
    );
    expect(dialog).not.toHaveTextContent("repairing what it can");
    expect(screen.queryByText("Damaged files")).toBeNull();
  });

  it("build parity SnapRAID can't read from scratch, only once the pool's name is typed", async () => {
    const sent: unknown[] = [];
    const user = userEvent.setup();
    const broken = parityPool({ sync: "failed", unreadable: true, synced: false, built: false });
    renderShell({
      modules: [storage],
      messages,
      path: "/storage/pools/pool_3",
      api: api({
        "GET /api/v1/storage/pools": () => json({ items: [broken] }),
        "GET /api/v1/storage/pools/pool_3": () => json(broken),
        "POST /api/v1/storage/pools/pool_3/actions/build_parity": async (request) => {
          sent.push(await request.json());
          return json(
            changeSet({
              id: "chg_build",
              title: "Build the parity of array from scratch",
              risk: "high",
              effects: [
                {
                  type: "storage",
                  action: "reset-parity",
                  target: "array",
                  destructive: true,
                },
              ],
              changes: [
                {
                  op: "action",
                  action: "build_parity",
                  kind: "storage.pool",
                  id: "pool_3",
                  scope: { level: "server" },
                  source: { type: "request" },
                },
              ],
            }),
          );
        },
      }),
    });
    const alert = (await screen.findByText("This pool is degraded")).closest(
      "[role=alert]",
    ) as HTMLElement;
    expect(alert).toHaveTextContent(
      "SnapRAID can't read its list of the pool's files on any of the pool's disks",
    );
    // It was built once, which gives nothing back now.
    expect(
      screen.getByText(
        "Parity can't be read. Until it's built from scratch, a disk that fails loses its own files.",
      ),
    ).toBeInTheDocument();
    expect(screen.queryByText(/files of one failed disk can be rebuilt/)).toBeNull();
    await user.click(within(alert).getByRole("button", { name: "Build parity from scratch" }));
    expect(await screen.findByRole("dialog")).toHaveTextContent(
      "until it's done the parity can't give back the files of a disk that fails",
    );
    await waitFor(() => expect(sent).toEqual([{ confirm: "array" }]));
    await user.click(
      await within(await screen.findByRole("dialog")).findByRole("button", { name: "Apply" }),
    );
    const confirm = await screen.findByRole("alertdialog", {
      name: "Build the parity of array from scratch?",
    });
    const apply = within(confirm).getByRole("button", {
      name: "Build the parity of array from scratch",
    });
    expect(apply).toBeDisabled();
    await user.type(within(confirm).getByRole("textbox"), "array");
    expect(apply).toBeEnabled();
  });

  it("offer to build parity from scratch for a pool whose parity isn't to be trusted, but not without parity disks or read-only", async () => {
    const user = userEvent.setup();
    let body: unknown;
    const show = (pool: Resource) =>
      renderShell({
        modules: [storage],
        messages,
        path: "/storage/pools/pool_3",
        api: api({
          "GET /api/v1/storage/pools": () => json({ items: [pool] }),
          "GET /api/v1/storage/pools/pool_3": () => json(pool),
          "POST /api/v1/storage/pools/pool_3/actions/build_parity": async (request) => {
            body = await request.json();
            return json(changeSet({ id: "chg_build", title: "Build the parity of array" }));
          },
        }),
      });
    const name = "Build parity from scratch";
    let page = show(parityPool({}, { readOnly: true }));
    expect(await screen.findByRole("heading", { name: "Danger zone" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name })).toBeNull();
    page.unmount();

    page = show(parityPool({}, { disks: [{ serial: "H0003", role: "data", slot: "disk1" }] }));
    expect(await screen.findByRole("heading", { name: "Danger zone" })).toBeInTheDocument();
    expect(screen.queryByRole("button", { name })).toBeNull();
    page.unmount();

    show(parityPool({}));
    const zone = (await screen.findByRole("heading", { name: "Danger zone" })).closest(
      "section",
    ) as HTMLElement;
    expect(within(zone).getByText(/^For parity that can't be read/)).toBeInTheDocument();
    await user.click(within(zone).getByRole("button", { name }));
    await waitFor(() => expect(body).toEqual({ confirm: "array" }));
    // One button, as nothing about the pool needs it.
    expect(screen.queryByText("This pool is degraded")).toBeNull();
  });

  it("list the folders at the top of a pool, with what each is shared as, and share one where it is", async () => {
    const shareKind = {
      ...kind("shares.share", "shares", "Share", "name"),
      module: "shares",
      path: "/api/v1/shares/shares",
    } as Kind;
    renderShell({
      modules: [storage],
      messages,
      path: "/storage/pools/pool_1",
      api: api({
        "GET /api/v1/kinds": () => json({ kinds: [...kinds, shareKind] }),
        "GET /api/v1/storage/pools/pool_1/folders": () =>
          json({
            mount: "/mnt/racksail/media",
            mounted: true,
            folders: [
              { name: "Films de l'été", path: "/mnt/racksail/media/Films de l'été" },
              { name: "Photos", path: "/mnt/racksail/media/Photos", volume: "vol_2", inside: true },
              {
                name: "TV shows",
                path: "/mnt/racksail/media/TV shows",
                volume: "vol_1",
                owner: "share_1",
                ownerKind: "shares.share",
                ownerName: "TV-shows",
              },
            ],
          }),
      }),
    });
    expect(
      await screen.findByRole("heading", { name: "Folders at the top of the pool" }),
    ).toBeInTheDocument();
    const share = await screen.findByRole("link", {
      name: "Share the folder Films de l'été where it is",
    });
    const href = new URL(share.getAttribute("href") ?? "", "https://panel.example.com");
    expect(href.pathname).toBe("/shares/shares/new");
    expect(Object.fromEntries(href.searchParams)).toEqual({
      pool: "pool_1",
      existing: "/mnt/racksail/media/Films de l'été",
      name: "Films-de-lete",
    });
    expect(screen.getByText("/mnt/racksail/media/Films de l'été")).toHaveAttribute(
      "translate",
      "no",
    );
    // A folder shared already links to its share, and offers no second one.
    expect(screen.getByText("Shared as")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "TV-shows" })).toHaveAttribute(
      "href",
      "/shares/shares/share_1",
    );
    expect(
      screen.queryByRole("link", { name: "Share the folder TV shows where it is" }),
    ).not.toBeInTheDocument();
    // Nor does one that holds a volume, which it names.
    expect(screen.getByRole("link", { name: "vol_2" })).toHaveAttribute(
      "href",
      "/storage/volumes/vol_2",
    );
    expect(
      screen.queryByRole("link", { name: "Share the folder Photos where it is" }),
    ).not.toBeInTheDocument();
  });

  it("offer to share no folder while shares are off, or to someone who may not make them", async () => {
    const folders = {
      mount: "/mnt/racksail/media",
      mounted: true,
      folders: [{ name: "Movies", path: "/mnt/racksail/media/Movies" }],
    };
    const shareKind = {
      ...kind("shares.share", "shares", "Share", "name"),
      module: "shares",
    } as Kind;
    const first = renderShell({
      modules: [storage],
      messages,
      path: "/storage/pools/pool_1",
      api: api({ "GET /api/v1/storage/pools/pool_1/folders": () => json(folders) }),
    });
    expect(await screen.findByText("/mnt/racksail/media/Movies")).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /Share the folder/ })).not.toBeInTheDocument();
    first.unmount();
    renderShell({
      modules: [storage],
      messages,
      path: "/storage/pools/pool_1",
      can: (permission) => permission !== "shares.share.create",
      api: api({
        "GET /api/v1/kinds": () => json({ kinds: [...kinds, shareKind] }),
        "GET /api/v1/storage/pools/pool_1/folders": () => json(folders),
      }),
    });
    expect(await screen.findByText("/mnt/racksail/media/Movies")).toBeInTheDocument();
    expect(screen.queryByRole("link", { name: /Share the folder/ })).not.toBeInTheDocument();
  });

  it("list no folders of a pool that isn't mounted", async () => {
    renderShell({
      modules: [storage],
      messages,
      path: "/storage/pools/pool_1",
      api: api({
        "GET /api/v1/storage/pools/pool_1/folders": () =>
          json({ mount: "/mnt/racksail/media", mounted: false, folders: [] }),
      }),
    });
    expect(
      await screen.findByText("The pool isn't mounted, so its folders can't be listed now"),
    ).toBeInTheDocument();
  });

  it("explain the steps ZFS takes before it can be used, and allow it through a preview", async () => {
    let body: unknown;
    const user = userEvent.setup();
    renderShell({
      modules: [storage],
      messages,
      path: "/settings/storage/disks",
      api: api({
        "PUT /api/v1/core/modules/mod_storage": async (request) => {
          body = await request.json();
          return json(changeSet({ id: "chg_zfs", title: "Allow ZFS", risk: "medium" }));
        },
      }),
    });
    expect(await screen.findByText("Enroll the module key")).toBeInTheDocument();
    expect(
      screen.getByText(/only loads kernel modules signed with a key the firmware trusts/),
    ).toBeInTheDocument();
    await user.click(await screen.findByRole("button", { name: "Allow ZFS" }));
    await waitFor(() =>
      expect(body).toEqual({
        spec: { module: "storage", enabled: true, optIn: ["zfs"] },
        revision: 3,
      }),
    );
  });

  it("say when ZFS isn't compiled for the kernel that runs or the one that comes next", async () => {
    renderShell({
      modules: [storage],
      messages,
      path: "/settings/storage/disks",
      api: api({
        "GET /api/v1/storage/zfs": () =>
          json({
            ...zfs,
            allowed: true,
            installed: true,
            problems: [{ code: "not_compiled", kernel: "6.12.57+deb13-amd64" }],
          }),
      }),
    });
    expect(
      await screen.findByText("ZFS isn't compiled for the kernel 6.12.57+deb13-amd64"),
    ).toBeInTheDocument();
    expect(
      screen.getByText(/\/var\/log\/racksail-zfs-build\.log on the server/),
    ).toBeInTheDocument();
  });

  it("warn before a restart into a kernel ZFS isn't compiled for", async () => {
    renderShell({
      modules: [storage],
      messages,
      path: "/settings/storage/disks",
      api: api({
        "GET /api/v1/storage/zfs": () =>
          json({
            ...zfs,
            allowed: true,
            installed: true,
            loaded: true,
            version: "2.3.2",
            problems: [{ code: "next_kernel", kernel: "6.12.63+deb13-amd64" }],
          }),
      }),
    });
    expect(
      await screen.findByText("ZFS isn't compiled for the next kernel yet"),
    ).toBeInTheDocument();
    expect(
      screen.getByText(/starts with the kernel 6\.12\.63\+deb13-amd64 next/),
    ).toBeInTheDocument();
    expect(screen.getByText("ZFS 2.3.2 is ready")).toBeInTheDocument();
  });

  it("enroll the module key only after a dry run, with the key its preview made", async () => {
    const calls: { dryRun: boolean; key: string | null; body: unknown }[] = [];
    const user = userEvent.setup();
    renderShell({
      modules: [storage],
      messages,
      path: "/settings/storage/disks",
      api: api({
        "GET /api/v1/storage/zfs": () => json({ ...zfs, allowed: true, installed: true }),
        "POST /api/v1/storage/zfs/key": async (request) => {
          calls.push({
            dryRun: new URL(request.url).searchParams.get("dryRun") === "true",
            key: request.headers.get("Idempotency-Key"),
            body: await request.json(),
          });
          return json({ pending: true });
        },
      }),
    });
    // Passwords that differ aren't sent; the form says so and goes there.
    await user.type(await screen.findByLabelText("One-time password"), "blue screen");
    await user.type(screen.getByLabelText("The password again"), "blue scree");
    await user.click(screen.getByRole("button", { name: "Enroll the key" }));
    expect(screen.getByText("One field needs attention.")).toBeInTheDocument();
    expect(screen.getByLabelText("The password again")).toHaveFocus();
    expect(calls).toEqual([]);
    await user.type(screen.getByLabelText("The password again"), "n");
    await user.click(screen.getByRole("button", { name: "Enroll the key" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).getByText(/until then, ZFS doesn't load/)).toBeInTheDocument();
    expect(calls).toEqual([{ dryRun: true, key: null, body: { password: "blue screen" } }]);
    await user.click(within(dialog).getByRole("button", { name: "Enroll the key" }));
    await waitFor(() => expect(calls).toHaveLength(2));
    expect(calls[1]).toEqual({
      dryRun: false,
      key: expect.any(String),
      body: { password: "blue screen" },
    });
    await waitFor(() => expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument());
  });

  it("enroll nothing when the dry run finds the firmware needs no key", async () => {
    const calls: boolean[] = [];
    const user = userEvent.setup();
    renderShell({
      modules: [storage],
      messages,
      path: "/settings/storage/disks",
      api: api({
        "GET /api/v1/storage/zfs": () => json({ ...zfs, allowed: true, installed: true }),
        "POST /api/v1/storage/zfs/key": (request) => {
          calls.push(new URL(request.url).searchParams.get("dryRun") === "true");
          return json({ pending: false });
        },
      }),
    });
    await user.type(await screen.findByLabelText("One-time password"), "blue screen");
    await user.type(screen.getByLabelText("The password again"), "blue screen");
    await user.click(screen.getByRole("button", { name: "Enroll the key" }));
    expect(await screen.findByText(/there is nothing to enroll/)).toBeInTheDocument();
    expect(screen.queryByRole("alertdialog")).not.toBeInTheDocument();
    expect(calls).toEqual([true]);
  });
});

describe("a volume's page", () => {
  const owned = () => {
    const volume = resource(
      "vol_1",
      "storage.volume",
      { name: "data", pool: "pool_1", purpose: "share" },
      { path: "/mnt/racksail/media/shares/share_1/data" },
    );
    volume.labels = { "racksail.com/owner": "share_1" };
    return volume;
  };

  it("offers no delete while what it was made for still keeps its data there", async () => {
    const volume = owned();
    renderShell({
      modules: [storage],
      messages,
      path: "/storage/volumes/vol_1",
      api: api({
        "GET /api/v1/storage/volumes": () => json({ items: [volume] }),
        "GET /api/v1/storage/volumes/vol_1": () => json(volume),
        "GET /api/v1/resources/share_1": () => json({ id: "share_1", kind: "shares.share" }),
      }),
    });
    expect(
      await screen.findByText(
        "It keeps the data of what it was made for, which still uses it, so it goes, or stays as a kept volume, only when that is deleted.",
      ),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Delete the volume" })).toBeNull();
  });

  it("can be deleted once what it was made for is gone", async () => {
    const volume = owned();
    renderShell({
      modules: [storage],
      messages,
      path: "/storage/volumes/vol_1",
      api: api({
        "GET /api/v1/storage/volumes": () => json({ items: [volume] }),
        "GET /api/v1/storage/volumes/vol_1": () => json(volume),
      }),
    });
    expect(await screen.findByRole("button", { name: "Delete the volume" })).toBeInTheDocument();
    expect(
      screen.getByText("Deletes the volume and everything in it, with its snapshots."),
    ).toBeInTheDocument();
  });
});

describe("the storage tab of a share, an app or a machine", () => {
  it("says, when no volume was made for it, what shows there once one is", async () => {
    const other = resource(
      "vol_1",
      "storage.volume",
      { name: "photos", pool: "pool_1" },
      { path: "/mnt/racksail/media/photos" },
    );
    other.labels = { "racksail.com/owner": "share_2" };
    const share = resource("share_1", "shares.share", { name: "family" }, {});
    renderWithProviders(<OwnerVolumesTab kind="shares.share" resource={share} />, {
      messages,
      api: api({ "GET /api/v1/storage/volumes": () => json({ items: [other] }) }),
    });
    expect(await screen.findByText("No volumes of its own")).toBeInTheDocument();
    expect(
      screen.getByText(
        "The volumes made for it on the pools show here, with the space they use and their snapshots.",
      ),
    ).toBeInTheDocument();
    expect(screen.queryByText("photos")).not.toBeInTheDocument();
  });
});

describe("the name of a share made of a folder", () => {
  it("is made of the folder's as a migration's are", () => {
    expect(shareNameFor("Movies")).toBe("Movies");
    expect(shareNameFor("TV shows")).toBe("TV-shows");
    expect(shareNameFor("Films de l'été")).toBe("Films-de-lete");
    expect(shareNameFor("._Rock+Roll")).toBe("Rock-Roll");
    expect(shareNameFor("x".repeat(80))).toHaveLength(64);
  });
});

describe("the new pool's sums", () => {
  it("count what each layout keeps", () => {
    const four = [4e12, 4e12, 4e12, 4e12];
    expect(usableBytes("mdadm", "raid5", four)).toBe(12e12);
    expect(usableBytes("mdadm", "raid6", four)).toBe(8e12);
    expect(usableBytes("btrfs", "raid1", [4e12, 2e12])).toBe(3e12);
    expect(usableBytes("zfs", "raidz2", four)).toBe(8e12);
    expect(usableBytes("parity", "", [8e12, 4e12])).toBe(12e12);
    expect(redundancy("zfs", "mirror", 3, 0)).toBe(2);
    expect(redundancy("btrfs", "single", 2, 0)).toBe(0);
    expect(redundancy("parity", "", 4, 2)).toBe(2);
  });
});

describe("the storage module's catalogs", () => {
  it("are valid messages, each in one catalog", () => {
    const broken: string[] = [];
    for (const [id, text] of Object.entries({ ...catalog, ...screenCatalog })) {
      try {
        parse(text, { requiresOtherClause: true });
      } catch (e) {
        broken.push(`${id}: ${(e as Error).message}`);
      }
    }
    expect(broken).toEqual([]);
    expect(Object.keys(screenCatalog).filter((id) => id in catalog)).toEqual([]);
  });

  it("keep in the shell's what the shell shows before a screen opens", () => {
    const shown = [
      storage.name,
      storageRest.description,
      ...(storage.nav ?? []).map((e) => e.label),
      ...(storage.routes ?? []).map((r) => r.title),
      ...(storage.homeCards ?? []).map((c) => c.title),
      ...(storageRest.settings ?? []).flatMap((p) => [p.title, p.description]),
      ...(storageRest.commands ?? []).map((c) => c.label),
      ...(storageRest.tabs ?? []).map((t) => t.title),
      ...(storageRest.assistantHints ?? []).flatMap((h) => [h.description, ...(h.examples ?? [])]),
    ];
    expect(shown.map((d) => d?.id).filter((id) => !id || !(id in catalog))).toEqual([]);
  });
});
