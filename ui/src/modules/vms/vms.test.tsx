import { parse } from "@formatjs/icu-messageformat-parser";
import { screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { beforeAll, describe, expect, it } from "vitest";
import type { Kind, Resource } from "@/app/screens/resources/kinds";
import { shellMessages } from "@/lib/i18n";
import { pseudoMessage } from "@/lib/pseudo";
import { untranslatedText } from "@/test/pseudo";
import { fakeApi, json, renderApp, renderShell } from "@/test/render";
import { changeSet } from "@/test/resources";
import type { HostReport, PCIReport } from "./api";
import { loadVmsMessages } from "./i18n";
import vms from "./index";
import englishEntry from "./messages/en.json";
import errors from "./messages/errors/en.json";
import englishRest from "./messages/rest/en.json";
import screens from "./screens/messages/en.json";

const english = { ...englishEntry, ...englishRest };

const messages = { ...shellMessages, ...english };

// The screens and their words load the first time one shows, as in the
// panel; loading them up front keeps the first test from timing out on a
// busy machine while they are compiled.
beforeAll(async () => {
  await Promise.all([
    import("./screens/machines"),
    import("./screens/machine"),
    import("./screens/new"),
    import("./screens/isos"),
    import("./screens/host"),
    loadVmsMessages("en"),
  ]);
}, 60_000);

function pci(address: string, fields: Partial<PCIReport> = {}): PCIReport {
  return {
    address,
    vendorId: "10de",
    deviceId: "2684",
    class: "0300",
    iommuGroup: 1,
    passable: true,
    ...fields,
  } as PCIReport;
}

/** A server with a graphics card and its audio behind a bridge, the console's card and a disk controller. */
const host: HostReport = {
  arch: "amd64",
  cpu: { model: "Xeon", cores: 4, threads: 8, virtualization: "vmx" },
  memoryBytes: 8 << 30,
  firmware: { uefi: true } as HostReport["firmware"],
  kvm: true,
  iommu: true,
  hugepages: { total: 0, free: 0, pageBytes: 2 << 20 } as HostReport["hugepages"],
  checks: [],
  groups: [
    { id: 0, devices: [pci("0000:00:02.0", { bootVga: true, passable: false, iommuGroup: 0 })] },
    {
      id: 2,
      devices: [
        pci("0000:00:01.0", { class: "0604", passable: false, iommuGroup: 2 }),
        pci("0000:01:00.0", { iommuGroup: 2, name: "AD102", vendor: "NVIDIA" }),
        pci("0000:01:00.1", { iommuGroup: 2, class: "0403" }),
      ],
    },
    {
      id: 5,
      devices: [pci("0000:02:00.0", { class: "0106", iommuGroup: 5, usedBy: "vm_other" })],
    },
  ],
  usb: [
    {
      path: "1-1",
      bus: 1,
      device: 2,
      vendorId: "10c4",
      productId: "ea60",
      manufacturer: "Silicon Labs",
      product: "Zigbee stick",
    },
    { path: "1-0", bus: 1, device: 1, vendorId: "1d6b", productId: "0002", hub: true },
    {
      path: "1-2",
      bus: 1,
      device: 3,
      vendorId: "0658",
      productId: "0200",
      usedBy: "vm_other",
    },
  ],
} as HostReport;

const machineSpecSchema = {
  type: "object",
  additionalProperties: false,
  required: ["name", "type", "cpus", "memoryMB", "disks", "state"],
  properties: {
    name: { type: "string", description: "The machine's name" },
    description: { type: "string", description: "What the machine is for" },
    type: { type: "string", enum: ["vm", "container"], description: "vm or container" },
    cpus: {
      type: "integer",
      minimum: 1,
      maximum: 256,
      description: "How many virtual CPUs it has",
    },
    memoryMB: { type: "integer", minimum: 128, description: "Its memory, in MiB" },
    disks: {
      type: "array",
      description: "Its disks",
      items: {
        type: "object",
        properties: {
          name: { type: "string", description: "The disk's name" },
          sizeGB: { type: "integer", description: "Its size, in GiB" },
        },
      },
    },
    state: {
      type: "string",
      enum: ["running", "stopped", "paused"],
      description: "What it should do",
    },
  },
};

function kind(fields: Record<string, unknown> & { name: string }): Kind {
  return {
    module: "vms",
    description: "For tests.",
    scope: "server",
    levels: ["account"],
    risks: { create: "low", update: "medium", delete: "high" },
    actions: [],
    indexes: [],
    events: [],
    backup: { covered: true },
    spec: { type: "object", properties: { name: { type: "string" } } },
    status: { type: "object", properties: { phase: { type: "string" } } },
    inputs: {},
    outputs: {},
    ...fields,
  } as unknown as Kind;
}

const action = (name: string, title: string, extra: Record<string, unknown> = {}) => ({
  name,
  title,
  summary: title,
  description: `${title} the machine.`,
  risk: "low",
  ...extra,
});

const machineKind = kind({
  name: "vms.machine",
  title: "Machine",
  plural: "machines",
  prefix: "vm",
  path: "/api/v1/vms/machines",
  actions: [
    action("start", "Start"),
    action("stop", "Stop", { hasInput: true }),
    action("restart", "Restart", { hasInput: true }),
    action("pause", "Pause"),
    action("resume", "Resume"),
    action("snapshot", "Take snapshot", { hasInput: true }),
    action("restore", "Restore snapshot", { hasInput: true, destructive: true }),
    action("delete_snapshot", "Delete snapshot", { hasInput: true, destructive: true }),
    action("migrate", "Move to another server", { hasInput: true, long: true }),
  ],
  ui: { icon: "monitor-cog", titleField: "name", subtitleField: "description" },
  spec: machineSpecSchema,
  inputs: {
    stop: {
      type: "object",
      additionalProperties: false,
      properties: {
        force: {
          type: "boolean",
          description: "Whether to cut the power without asking the guest",
        },
      },
    },
  },
});

const isoKind = kind({
  name: "vms.iso",
  title: "ISO image",
  plural: "isos",
  prefix: "iso",
  path: "/api/v1/vms/isos",
  ui: { icon: "disc-3", titleField: "name" },
});

const templateKind = kind({
  name: "vms.template",
  title: "Machine template",
  plural: "templates",
  prefix: "vmtpl",
  path: "/api/v1/vms/templates",
  ui: { icon: "layout-template", titleField: "name" },
});

function machine(
  id: string,
  spec: Record<string, unknown>,
  status: Record<string, unknown> = {},
  fields: Partial<Resource> = {},
): Resource {
  return {
    id,
    kind: "vms.machine",
    scope: { level: "server" },
    generation: 1,
    revision: 4,
    createdAt: "2026-10-01T10:00:00Z",
    updatedAt: "2026-10-01T10:00:00Z",
    spec: {
      type: "vm",
      source: { type: "image", image: "debian/13/cloud" },
      cpus: 2,
      memoryMB: 2048,
      disks: [{ name: "root", sizeGB: 20 }],
      networks: [{ name: "eth0", mode: "nat" }],
      firmware: { type: "uefi", secureBoot: true },
      state: "running",
      ...spec,
    },
    status: { phase: "ready", observedGeneration: 1, ...status },
    ...fields,
  } as Resource;
}

const web1 = machine(
  "vm_01k0000000000000000000web1",
  { name: "web1", description: "The shop's web server" },
  {
    state: "running",
    addresses: [{ nic: "eth0", address: "10.64.0.21", prefix: 24 }],
    usage: { cpuSeconds: 90, memoryBytes: 512 << 20, diskBytes: 3 << 30 },
    bridges: { eth0: "rsbr0" },
    snapshots: [
      { name: "before-upgrade", createdAt: "2026-10-10T10:00:00Z", sizeBytes: 1 << 30 },
      { name: "auto-1", createdAt: "2026-10-11T03:00:00Z", scheduled: true },
    ],
  },
);

const box = machine(
  "vm_01k0000000000000000000box1",
  { name: "box", type: "container", firmware: undefined },
  { state: "stopped" },
  { scope: { level: "account", id: "acct_01k00000000000000000000001" } },
);

type Route = (request: Request) => Response | Promise<Response>;

/** A panel with the module's kinds and two machines, recording what it is sent. */
function panel(routes: Record<string, Route> = {}) {
  const sent: { method: string; path: string; search: string; body: unknown }[] = [];
  const record =
    (route: Route): Route =>
    async (request) => {
      const url = new URL(request.url);
      const text = request.method === "GET" ? "" : await request.clone().text();
      let body: unknown;
      try {
        body = text ? JSON.parse(text) : undefined;
      } catch {
        body = text;
      }
      sent.push({ method: request.method, path: url.pathname, search: url.search, body });
      return route(request);
    };
  const all: Record<string, Route> = {
    "GET /api/v1/kinds": () => json({ kinds: [machineKind, isoKind, templateKind] }),
    "GET /api/v1/kinds/vms.machine": () => json(machineKind),
    "GET /api/v1/vms/machines": (request) => {
      const pool = new URL(request.url).searchParams.get("storagePool");
      return json({
        items: pool
          ? [{ ...web1, spec: { ...(web1.spec as Record<string, unknown>), storagePool: pool } }]
          : [web1, box],
      });
    },
    [`GET /api/v1/vms/machines/${web1.id}`]: () => json(web1),
    [`GET /api/v1/vms/machines/${box.id}`]: () => json(box),
    "GET /api/v1/vms/isos": () => json({ items: [] }),
    "GET /api/v1/vms/templates": () => json({ items: [] }),
    "GET /api/v1/vms/host": () => json({ ...host, incus: "6.0.4" }),
    "GET /api/v1/vms/catalog": () =>
      json({
        templates: [
          {
            id: "debian-13",
            popular: true,
            template: {
              name: "Debian 13",
              description: "Debian 13 from its cloud image.",
              type: "vm",
              os: "linux",
              image: "debian/13/cloud",
              cpus: 2,
              memoryMB: 2048,
              diskGB: 20,
              network: "nat",
              firmware: { type: "uefi", secureBoot: true },
              cloudInit: {},
            },
          },
        ],
        imageServer: "https://images.linuxcontainers.org",
        drivers: {
          url: "https://fedorapeople.org/groups/virt/virtio-win/direct-downloads/stable-virtio/virtio-win.iso",
          name: "virtio-win.iso",
        },
      }),
    "GET /api/v1/me/ssh-keys": () =>
      json({
        keys: [
          {
            id: "sshkey_1",
            name: "laptop",
            type: "ssh-ed25519",
            fingerprint: "SHA256:x",
            user: "user_1",
            publicKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGFw ana@laptop",
          },
        ],
      }),
    "GET /api/v1/changesets": () => json({ changeSets: [] }),
    ...routes,
  };
  return {
    api: fakeApi(Object.fromEntries(Object.entries(all).map(([k, route]) => [k, record(route)]))),
    sent,
  };
}

function show(path: string, routes: Record<string, Route> = {}) {
  const p = panel(routes);
  const view = renderShell({ modules: [vms], messages, path, api: p.api, states: { vms: "on" } });
  return { ...p, ...view };
}

describe("the module's catalogs", () => {
  it("are valid messages under the module's id, with no id in two", () => {
    for (const catalog of [english, screens]) {
      for (const [id, text] of Object.entries(catalog)) {
        expect(id.startsWith("vms."), id).toBe(true);
        expect(() => parse(text, { requiresOtherClause: true }), id).not.toThrow();
      }
    }
    // Error codes' messages load only for other languages, since the
    // panel's answers explain errors in English.
    for (const [id, text] of Object.entries(errors)) {
      expect(id.startsWith("error.vms."), id).toBe(true);
      expect(() => parse(text, { requiresOtherClause: true }), id).not.toThrow();
    }
    const ids = [english, screens, errors].flatMap((c) => Object.keys(c));
    expect(ids.filter((id, i) => ids.indexOf(id) !== i)).toEqual([]);
  });
});

describe("the machines", () => {
  it("are listed with their state, kind and address", async () => {
    show("/vms");
    expect(await screen.findByRole("link", { name: "web1" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "box" })).toBeInTheDocument();
    expect(screen.getByText("10.64.0.21")).toBeInTheDocument();
    expect(screen.getAllByText("Running").length).toBeGreaterThan(0);
    expect(screen.getByText("System container")).toBeInTheDocument();
    expect(screen.getByRole("link", { name: /New machine/ })).toHaveAttribute(
      "href",
      "/vms/machines/new",
    );
  });

  it("show what is off while the module is", async () => {
    const p = panel();
    renderShell({ modules: [vms], messages, path: "/vms", api: p.api, states: { vms: "off" } });
    expect(await screen.findByText(/is off/)).toBeInTheDocument();
  });

  it("stop through the change preview, asking first whether to cut the power", async () => {
    const user = userEvent.setup();
    const { sent } = show("/vms", {
      [`POST /api/v1/vms/machines/${web1.id}/actions/stop`]: () =>
        json(changeSet({ id: "chg_stop", title: "Stop web1", changes: [] })),
    });
    await user.click(await screen.findByRole("button", { name: "Actions for web1" }));
    await user.click(await screen.findByRole("menuitem", { name: "Stop" }));
    const dialog = await screen.findByRole("dialog");
    await user.click(await within(dialog).findByRole("button", { name: /preview/i }));
    await waitFor(() =>
      expect(
        sent.some((s) => s.path.endsWith("/actions/stop") && s.search === "?dryRun=true"),
      ).toBe(true),
    );
  });
});

describe("a machine's screen", () => {
  it("shows what it does, what it uses and its hardware", async () => {
    show(`/vms/machines/${web1.id}`);
    expect(await screen.findByRole("heading", { name: "web1" })).toBeInTheDocument();
    expect(screen.getByText("The shop's web server")).toBeInTheDocument();
    expect(screen.getByText("Memory in use")).toBeInTheDocument();
    expect(screen.getByText("eth0: Behind the server (NAT), on rsbr0")).toBeInTheDocument();
    expect(screen.getByText("UEFI with Secure Boot")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Stop" })).toBeInTheDocument();
  });

  it("says which way it went wrong: its settings not applied, or an error Incus reports", async () => {
    const failed = machine(
      web1.id,
      { name: "web1" },
      { phase: "failed", message: "The disk is full." },
    );
    const first = show(`/vms/machines/${web1.id}`, {
      [`GET /api/v1/vms/machines/${web1.id}`]: () => json(failed),
    });
    expect(await screen.findByText("Its settings couldn't be applied")).toBeInTheDocument();
    expect(screen.getByText("The disk is full.")).toBeInTheDocument();
    first.unmount();

    const broken = machine(
      web1.id,
      { name: "web1" },
      {
        phase: "degraded",
        state: "error",
        message: "Incus reports the machine in an error state.",
      },
    );
    show(`/vms/machines/${web1.id}`, {
      [`GET /api/v1/vms/machines/${web1.id}`]: () => json(broken),
    });
    expect(await screen.findByText("The machine isn't running as it should")).toBeInTheDocument();
    expect(screen.getByText("Incus reports the machine in an error state.")).toBeInTheDocument();
    expect(screen.queryByText("Its settings couldn't be applied")).not.toBeInTheDocument();
  });

  it("lists its snapshots, newest first, and restores one after its name is typed", async () => {
    const user = userEvent.setup();
    const { sent } = show(`/vms/machines/${web1.id}?tab=snapshots`, {
      [`POST /api/v1/vms/machines/${web1.id}/actions/restore`]: () =>
        json(changeSet({ id: "chg_restore", title: "Restore web1", risk: "high", changes: [] })),
    });
    const rows = await screen.findAllByRole("row");
    expect(within(rows[1] as HTMLElement).getByText("auto-1")).toBeInTheDocument();
    expect(within(rows[2] as HTMLElement).getByText("before-upgrade")).toBeInTheDocument();
    await user.click(within(rows[2] as HTMLElement).getByRole("button", { name: "Restore" }));
    await screen.findByRole("dialog");
    await waitFor(() =>
      expect(sent.find((s) => s.path.endsWith("/actions/restore"))?.body).toEqual({
        snapshot: "before-upgrade",
      }),
    );
  });

  it("passes a graphics card through with its group", async () => {
    const user = userEvent.setup();
    const { sent } = show(`/vms/machines/${web1.id}?tab=devices`, {
      [`PUT /api/v1/vms/machines/${web1.id}`]: () =>
        json(changeSet({ id: "chg_gpu", title: "Pass it through", changes: [] })),
    });
    await user.click(await screen.findByRole("combobox", { name: "PCI device" }));
    await user.click(await screen.findByRole("option", { name: /0000:01:00.0/ }));
    await user.click(screen.getAllByRole("button", { name: "Add" })[0] as HTMLElement);
    await waitFor(() => expect(sent.some((s) => s.method === "PUT")).toBe(true));
    const update = sent.find((s) => s.method === "PUT");
    expect(update?.search).toBe("?dryRun=true");
    const body = update?.body as { spec: { pci: unknown }; revision: number } | undefined;
    expect(body?.spec.pci).toEqual([
      { address: "0000:01:00.0", gpu: true },
      { address: "0000:01:00.1" },
    ]);
    expect(body?.revision).toBe(4);
  });

  it("of an account keeps the server's devices to the server's machines", async () => {
    show(`/vms/machines/${box.id}?tab=devices`);
    expect(
      await screen.findByText("Devices of the server go to the server's own machines only."),
    ).toBeInTheDocument();
    expect(screen.queryByRole("combobox", { name: "PCI device" })).toBeNull();
  });

  it("is titled as missing once the machine is gone", async () => {
    show("/vms/machines/vm_01k0000000000000000000gone");
    expect(
      await screen.findByRole("heading", { level: 1, name: "This machine isn't here" }),
    ).toBeInTheDocument();
  });

  it("offers to start a machine that isn't running instead of its console", async () => {
    show(`/vms/machines/${box.id}?tab=console`);
    expect(await screen.findByText("box isn't running")).toBeInTheDocument();
  });

  it("opens its settings where Edit leads", async () => {
    const view = show(`/vms/machines/${web1.id}/edit`);
    await waitFor(() => expect(view.router.state.location.search).toEqual({ tab: "settings" }));
    expect(await screen.findByRole("button", { name: "Preview the change" })).toBeInTheDocument();
    // A disk's fields are named as the catalog names every disk's.
    expect(screen.getByRole("spinbutton", { name: /Size, in GiB/ })).toHaveValue(20);
  });
});

describe("a new machine", () => {
  it("is made from a template, with its hardware and cloud-init, after its preview", async () => {
    const user = userEvent.setup();
    const { sent } = show("/vms/machines/new", {
      "POST /api/v1/vms/machines": () =>
        json(changeSet({ id: "chg_new", title: "Make debian", risk: "low" })),
    });
    await user.click(await screen.findByRole("button", { name: /Debian 13/ }));
    await user.click(screen.getByRole("button", { name: "Next" }));

    const name = await screen.findByRole("textbox", { name: "Name" });
    expect(name).toHaveValue("debian");
    await user.clear(name);
    await user.type(name, "web1");
    await user.click(screen.getByRole("button", { name: "Next" }));
    expect(
      await screen.findByText("web1 is already the name of another machine."),
    ).toBeInTheDocument();
    await user.clear(name);
    await user.type(name, "shop");
    await user.click(screen.getByRole("button", { name: "Next" }));

    await user.type(await screen.findByRole("textbox", { name: "User" }), "ana");
    await user.click(screen.getByRole("button", { name: "Add my SSH key" }));
    await user.type(screen.getByRole("textbox", { name: "Packages" }), "nginx git");
    await user.click(screen.getByRole("button", { name: "Next" }));

    expect(await screen.findByText("shop is ready to be made")).toBeInTheDocument();
    await user.click(screen.getByRole("button", { name: "Preview the machine" }));
    await screen.findByRole("dialog");
    const preview = sent.find((s) => s.method === "POST" && s.path === "/api/v1/vms/machines");
    expect(preview?.search).toBe("?dryRun=true");
    const body = preview?.body as { id: string; scope: unknown; spec: Record<string, unknown> };
    expect(body.id).toMatch(/^vm_/);
    expect(body.scope).toEqual({ level: "server" });
    expect(body.spec).toMatchObject({
      name: "shop",
      type: "vm",
      source: { type: "image", image: "debian/13/cloud" },
      cpus: 2,
      memoryMB: 2048,
      networks: [{ name: "eth0", mode: "nat" }],
      cloudInit: {
        user: "ana",
        sshKeys: ["ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGFw ana@laptop"],
        packages: ["nginx", "git"],
      },
      state: "running",
    });
    expect(body.spec.description).toBeUndefined();
  });

  it("starts as a copy of the machine the command bar names", async () => {
    show(`/vms/machines/new?clone=${web1.id}`);
    const tab = await screen.findByRole("tab", { name: /A copy of a machine/ });
    expect(tab).toHaveAttribute("aria-selected", "true");
  });

  it("is saved as a template too when asked, in the same change", async () => {
    const user = userEvent.setup();
    const { sent } = show("/vms/machines/new", {
      "POST /api/v1/changesets": () => json(changeSet({ id: "chg_both", title: "Make both" })),
    });
    await user.click(await screen.findByRole("button", { name: /Debian 13/ }));
    await user.click(screen.getByRole("button", { name: "Next" }));
    await user.click(await screen.findByRole("button", { name: "Next" }));
    await user.click(await screen.findByRole("button", { name: "Next" }));
    await user.click(await screen.findByRole("switch", { name: /save these settings/ }));
    await user.click(screen.getByRole("button", { name: "Preview the machine" }));
    await screen.findByRole("dialog");
    const body = sent.find((s) => s.path === "/api/v1/changesets" && s.method === "POST")?.body as {
      changes: { op: string; kind: string; spec: { name: string } }[];
    };
    expect(body.changes.map((c) => `${c.op} ${c.kind} ${c.spec.name}`)).toEqual([
      "create vms.machine debian",
      "create vms.template debian",
    ]);
  });
});

describe("the ISO library", () => {
  it("downloads an image checked against the list of checksums beside it", async () => {
    const user = userEvent.setup();
    const { sent } = show("/vms/isos", {
      "POST /api/v1/vms/isos": () => json(changeSet({ id: "chg_iso", title: "Add an image" })),
    });
    const url = await screen.findByRole("textbox", { name: "URL" });
    await user.type(
      url,
      "https://cdimage.debian.org/debian-cd/current/amd64/iso-cd/debian-13.1.0-amd64-netinst.iso",
    );
    expect(screen.getByRole("textbox", { name: "Name" })).toHaveValue(
      "debian-13.1.0-amd64-netinst.iso",
    );
    await user.click(screen.getByRole("combobox", { name: "Check it against" }));
    await user.click(
      await screen.findByRole("option", { name: "The list of checksums beside it" }),
    );
    await user.type(
      screen.getByRole("textbox", { name: "List of checksums" }),
      "https://cdimage.debian.org/debian-cd/current/amd64/iso-cd/SHA256SUMS",
    );
    await user.click(screen.getByRole("button", { name: "Download" }));
    await screen.findByRole("dialog");
    expect(sent.find((s) => s.path === "/api/v1/vms/isos" && s.method === "POST")?.body).toEqual({
      spec: {
        name: "debian-13.1.0-amd64-netinst.iso",
        os: "linux",
        source: {
          type: "url",
          url: "https://cdimage.debian.org/debian-cd/current/amd64/iso-cd/debian-13.1.0-amd64-netinst.iso",
          checksum: {
            algorithm: "sha256",
            list: "https://cdimage.debian.org/debian-cd/current/amd64/iso-cd/SHA256SUMS",
          },
        },
      },
      scope: { level: "server" },
    });
  });

  it("refuses a download without its checksum", async () => {
    const user = userEvent.setup();
    const { sent } = show("/vms/isos");
    await user.type(
      await screen.findByRole("textbox", { name: "URL" }),
      "https://example.com/a.iso",
    );
    await user.click(screen.getByRole("button", { name: "Download" }));
    expect(await screen.findByText(/Paste the checksum/)).toBeInTheDocument();
    expect(sent.some((s) => s.method === "POST")).toBe(false);
  });
});

describe("the hardware", () => {
  it("lists PCI devices by IOMMU group with what can be passed through", async () => {
    const user = userEvent.setup();
    show("/vms/host");
    expect(await screen.findByText("Incus 6.0.4 runs the machines.")).toBeInTheDocument();
    expect(screen.getByText("The server's own console is on it.")).toBeInTheDocument();
    expect(screen.getAllByText("Can be passed through").length).toBe(2);
    expect(screen.getByText("Zigbee stick", { exact: false })).toBeInTheDocument();
    await user.click(screen.getByRole("switch", { name: /Only groups/ }));
    expect(screen.queryByText("The server's own console is on it.")).toBeNull();
  });
});

describe("what the module adds to other screens", () => {
  it("is a card of the machines on the home screen", async () => {
    show("/");
    expect(await screen.findByText("1 of 2 running")).toBeInTheDocument();
  });
});

describe("under a pseudo-locale", () => {
  it("leaves nothing on the module's screens outside the catalogs", {
    timeout: 60_000,
  }, async () => {
    const user = userEvent.setup();
    const x = (text: string) => pseudoMessage(text, "en-XA");
    const greekHost = {
      ...host,
      incus: "6.0.4",
      cpu: { ...host.cpu, model: "Ξέον" },
      groups: (host.groups ?? []).map((g) => ({
        ...g,
        devices: (g.devices ?? []).map((d) => ({
          ...d,
          vendor: "Νβίντια",
          name: "Κάρτα",
          vendorId: "1000",
          deviceId: "2000",
        })),
      })),
      usb: [
        {
          path: "1-1",
          bus: 1,
          device: 2,
          vendorId: "1001",
          productId: "2002",
          manufacturer: "Κατασκευαστής",
          product: "Ζίγκμπι",
        },
      ],
    };
    const greek = (r: Resource): Resource => ({
      ...r,
      status: {
        ...(r.status as Record<string, unknown>),
        addresses: [{ nic: "κάρτα", address: "10.64.0.21", prefix: 24 }],
        snapshots: [{ name: "πριν", createdAt: "2026-10-10T10:00:00Z", sizeBytes: 1 << 30 }],
      },
      spec: {
        ...(r.spec as Record<string, unknown>),
        name: r.id === web1.id ? "ιστός" : "κουτί",
        description: "Ο διακομιστής του καταστήματος",
        source: { type: "image", image: "δεμπιαν/13" },
      },
    });
    const { api } = panel({
      "GET /api/v1/vms/machines": () => json({ items: [greek(web1), greek(box)] }),
      [`GET /api/v1/vms/machines/${web1.id}`]: () => json(greek(web1)),
      "GET /api/v1/vms/host": () => json(greekHost),
      "GET /api/v1/vms/catalog": () =>
        json({
          templates: [
            {
              id: "debian-13",
              popular: true,
              template: {
                name: "Δεμπιαν",
                description: "Από την εικόνα του",
                type: "vm",
                image: "δεμπιαν/13",
                cpus: 2,
                memoryMB: 2048,
                diskGB: 20,
              },
            },
          ],
          imageServer: "https://images.linuxcontainers.org",
          drivers: { url: "https://example.com/v.iso", name: "β.iso" },
        }),
    });
    // Each screen, once what it shows from the panel is there.
    for (const [path, shown] of [
      ["/vms", "κουτί"],
      [`/vms/machines/${web1.id}`, "Ο διακομιστής του καταστήματος"],
      ["/vms/machines/new", "Δεμπιαν"],
      ["/vms/isos", x("Add an ISO image")],
      ["/vms/host", "Ξέον"],
    ] as const) {
      const { unmount } = renderApp(api, path, { locale: "en-XA" });
      // The first time, the whole app loads in the pseudo-locale, its
      // catalogs made from the English ones, which can take seconds on a
      // busy machine.
      await screen.findByRole("heading", { level: 1 }, { timeout: 15_000 });
      expect((await screen.findAllByText(shown)).length).toBeGreaterThan(0);
      expect(untranslatedText(), path).toEqual([]);
      if (path === `/vms/machines/${web1.id}`) {
        for (const tab of ["Snapshots", "Devices"]) {
          await user.click(screen.getByRole("tab", { name: x(tab) }));
          await screen.findByRole("tabpanel");
          expect(untranslatedText(), `${path} ${tab}`).toEqual([]);
        }
      }
      unmount();
    }
  });
});
