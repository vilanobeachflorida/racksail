import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from "@tanstack/react-router";
import { act, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ComponentType } from "react";
import type { MessageDescriptor } from "react-intl";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Grant } from "@/app/identity/api";
import screensCatalog from "@/app/screens/messages/en.json";
import type { Kind, Resource } from "@/app/screens/resources/kinds";
import type { ApiClient } from "@/lib/api/client";
import { shellMessages } from "@/lib/i18n";
import type { Messages } from "@/lib/messages";
import type { InboxItemView, ResourceContext } from "@/modules/types";
import { fakeApi, fakeLive, json, renderWithProviders } from "@/test/render";
import { changeSet } from "@/test/resources";
import Access, { grantsWith } from "./access";
import Address from "./address";
import { Confirm, signInStep } from "./confirm";
import HomeCard from "./home-card";
import home from "./index";
import MeshDevices from "./mesh-devices";
import MeshKeys from "./mesh-keys";
import catalogEntry from "./messages/en.json";
import errors from "./messages/errors/en.json";
import catalogRest from "./messages/rest/en.json";
import screensOwn from "./messages/screens/en.json";
import Overview from "./overview";
import Peer from "./peer";
import homeRest from "./rest";
import SensorSettings, { limitsProblem, typedNumber } from "./sensor-settings";
import Sensors from "./sensors";
import SignIn from "./sign-in";
import UPS from "./ups";
import Peers from "./vpn-peers";

const catalog = { ...catalogEntry, ...catalogRest };

const messages = { ...shellMessages, ...screensCatalog, ...catalog, ...screensOwn };

/**
 * What the shell has loaded before any of the module's screens, the words
 * of the module's entry and its rest: the module's own routes and settings
 * pages bring their screens' words themselves.
 */
const shellOnly = { ...shellMessages, ...catalog };

afterEach(() => {
  vi.restoreAllMocks();
});

/** A kind of the module, as the panel describes it, with what the screens read. */
function kind(name: string, plural: string, prefix: string): Kind {
  return {
    name,
    module: "home",
    title: name,
    plural,
    prefix,
    path: `/api/v1/home/${plural}`,
    description: "For tests.",
    scope: "server",
    risks: { create: "low", update: "low", delete: "medium" },
    actions: name === "home.wake_device" ? [{ name: "wake", title: "Wake", risk: "low" }] : [],
    indexes: [],
    events: [],
    backup: { covered: true },
    ui: { titleField: "name" },
    spec: { type: "object", properties: {} },
    status: { type: "object", properties: {} },
    inputs: {},
    outputs: {},
  } as unknown as Kind;
}

const kinds = [
  kind("home.ups", "ups", "ups"),
  kind("home.vpn", "vpns", "vpn"),
  kind("home.vpn_peer", "vpn-peers", "vpnpeer"),
  kind("home.mesh", "meshes", "mesh"),
  kind("home.mesh_user", "mesh-users", "meshuser"),
  kind("home.wake_device", "wake-devices", "wake"),
  kind("home.dynamic_dns", "dynamic-dns", "ddns"),
  kind("home.sensors", "sensors", "sensors"),
  kind("home.sso_app", "sso-apps", "ssoapp"),
  kind("home.oidc_client", "oidc-clients", "oidc"),
];

function resource(id: string, kindName: string, spec: unknown, status: unknown): Resource {
  return {
    id,
    kind: kindName,
    scope: { level: "server" },
    generation: 1,
    revision: 2,
    createdAt: "2026-10-01T10:00:00Z",
    updatedAt: "2026-10-20T09:30:00Z",
    labels: {},
    spec,
    status,
  } as unknown as Resource;
}

const vpn = resource(
  "vpn_01",
  "home.vpn",
  {
    interface: "wg0",
    port: 51820,
    network: "10.8.0.0/24",
    tunnel: "full",
    endpoint: "home.example.com",
  },
  {
    phase: "ready",
    publicKey: "6PDme8Eet3ltRywvEFY4HVeqZiv2B6Fk+yQOPqNSJz0=",
    endpoint: "home.example.com:51820",
    up: true,
  },
);

const phone = resource(
  "vpnpeer_01",
  "home.vpn_peer",
  {
    vpn: "vpn_01",
    name: "Ann's phone",
    address: "10.8.0.2",
    publicKey: "aGXPwfoWp0lCNzMS3MPHWxkxwfPSDW0DsGOslmtIkS0=",
  },
  {
    phase: "ready",
    address: "10.8.0.2",
    connected: true,
    endpoint: "198.51.100.20:51000",
    sentBytes: 8192,
    receivedBytes: 4096,
    lastHandshake: "2026-10-20T09:29:00Z",
  },
);

const config =
  "[Interface]\nPrivateKey = SDH527PvAlsKYv49dzYcto/C8CPr0sq43NESsOY59GA=\nAddress = 10.8.0.3/24\n\n[Peer]\nPublicKey = 6PDme8Eet3ltRywvEFY4HVeqZiv2B6Fk+yQOPqNSJz0=\nEndpoint = home.example.com:51820\n";

/** Renders a part of the module where its links work, against a fake API. */
function renderPart<P extends object>(
  Part: ComponentType<P>,
  props: P,
  api: ApiClient = fakeApi(),
  live = fakeLive().live,
  words: Messages = messages,
) {
  const root = createRootRoute({ component: () => <Part {...props} /> });
  const router = createRouter({
    routeTree: root,
    history: createMemoryHistory({ initialEntries: ["/"] }),
  });
  return renderWithProviders(<RouterProvider router={router} />, { api, messages: words, live });
}

/** An inbox item of the module's, as the panel answers with it. */
function item(code: string): InboxItemView {
  return {
    id: `home.${code}.ups_01`,
    code,
    source: "home",
    subject: "ups_01",
    category: "resource",
    severity: "critical",
    scope: { level: "server" },
    time: "2026-10-20T09:00:00Z",
    title: "The power is out",
    version: "1",
    actions: [],
  } as InboxItemView;
}

/** Every message the module's entry and its rest name, wherever it shows. */
function descriptors(): MessageDescriptor[] {
  const out: MessageDescriptor[] = [home.name, homeRest.description];
  for (const n of home.nav ?? []) out.push(n.label);
  for (const r of home.routes ?? []) out.push(r.title);
  for (const c of home.homeCards ?? []) out.push(c.title);
  for (const s of homeRest.settings ?? []) {
    out.push(s.title);
    if (s.description) out.push(s.description);
  }
  for (const c of homeRest.commands ?? []) out.push(c.label);
  for (const t of homeRest.tabs ?? []) out.push(t.title);
  for (const c of homeRest.resourceCommands ?? []) out.push(c.label);
  for (const h of homeRest.assistantHints ?? []) out.push(h.description, ...(h.examples ?? []));
  for (const p of homeRest.inbox ?? []) {
    for (const code of p.codes) {
      for (const a of p.actions(item(code))) out.push(a.label);
    }
  }
  return out;
}

describe("the home extras module", () => {
  it("has every message its entry and its rest name", () => {
    const missing = descriptors()
      .map((d) => String(d.id))
      .filter((id) => !Object.hasOwn(catalog, id));
    expect(missing).toEqual([]);
  });

  it("keeps its messages under its own id, each in one catalog", () => {
    for (const id of [...Object.keys(catalog), ...Object.keys(screensOwn)]) {
      expect(id.startsWith("home."), id).toBe(true);
    }
    for (const id of Object.keys(errors)) {
      expect(id.startsWith("error.home."), id).toBe(true);
    }
    expect(Object.keys(catalogRest).filter((id) => Object.hasOwn(catalogEntry, id))).toEqual([]);
    expect(Object.keys(screensOwn).filter((id) => Object.hasOwn(catalog, id))).toEqual([]);
  });

  it("has the inbox's words for every item it finds", () => {
    for (const code of [
      "on_battery",
      "replace_battery",
      "sensor_alert",
      "carrier_nat",
      "name_stale",
    ]) {
      expect(Object.hasOwn(catalog, `home.inbox.${code}`), code).toBe(true);
      expect(Object.hasOwn(catalog, `home.inbox.${code}.message`), code).toBe(true);
    }
  });

  it("names every kind in the person's words", () => {
    for (const k of kinds) {
      const name = k.name.slice("home.".length);
      for (const part of ["title", "plural", "noun", "nouns"]) {
        expect(Object.hasOwn(catalog, `home.kinds.${name}.${part}`), `${name}.${part}`).toBe(true);
      }
    }
  });

  it("opens the sensors from an alert about one of them", async () => {
    const navigate = vi.fn();
    const alert = homeRest.inbox?.find((p) => p.codes.includes("sensor_alert"));
    const actions = alert?.actions(item("sensor_alert")) ?? [];
    expect(actions).toHaveLength(1);
    await actions[0]?.run({ navigate, item: item("sensor_alert") });
    expect(navigate).toHaveBeenCalledWith("/home/sensor-readings");
    // The panel's own Open goes to the UPS or the name an item is about.
    expect(homeRest.inbox?.some((p) => p.codes.includes("on_battery"))).toBe(false);
  });

  it("loads every screen, card, page and tab its entry and its rest name", async () => {
    const parts = [
      ...(home.routes ?? []).map((r) => r.screen),
      ...(home.homeCards ?? []).map((c) => c.card),
      ...(homeRest.settings ?? []).map((s) => s.page),
      ...(homeRest.tabs ?? []).map((t) => t.tab),
    ];
    expect(parts.length).toBeGreaterThan(0);
    for (const load of parts) {
      expect((await load()).default).toBeTypeOf("function");
    }
  });
});

describe("a VPN's peers", () => {
  it("lists them and shows a new peer's configuration once, after its preview", async () => {
    const sent: string[] = [];
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds }),
      "GET /api/v1/home/vpn-peers": (request) => {
        expect(new URL(request.url).searchParams.get("vpn")).toBe("vpn_01");
        return json({ items: [phone] });
      },
      "POST /api/v1/home/vpns/vpn_01/peers": async (request) => {
        const dry = new URL(request.url).searchParams.get("dryRun") === "true";
        sent.push(`${dry ? "preview" : "apply"} ${JSON.stringify(await request.json())}`);
        const cs = changeSet({
          title: "Add Laptop to wg0",
          dryRun: dry,
          state: dry ? "planned" : "applying",
        });
        return dry
          ? json({ changeSet: cs, peer: "vpnpeer_02" })
          : json(
              {
                changeSet: cs,
                peer: "vpnpeer_02",
                config,
                qr: "data:image/png;base64,iVBORw0KGgo=",
                fileName: "laptop.conf",
              },
              202,
            );
      },
    });
    renderPart(Peers, { kind: "home.vpn", resource: vpn } as ResourceContext, api);
    expect(await screen.findByText("Ann's phone")).toBeInTheDocument();
    expect(screen.getByText("Connected from 198.51.100.20:51000")).toBeInTheDocument();
    expect(screen.getByText(/Peers connect to home.example.com:51820/)).toBeInTheDocument();

    // Sent without a name, or with only spaces, it says the name is missing.
    await userEvent.type(screen.getByLabelText("What is it?"), "  ");
    await userEvent.click(screen.getByRole("button", { name: "Add the peer" }));
    expect(screen.getByText("One field needs attention.")).toBeInTheDocument();
    expect(screen.getByText("Fill in this field.")).toBeInTheDocument();
    expect(screen.getByLabelText("What is it?")).toHaveFocus();
    expect(sent).toEqual([]);
    await userEvent.clear(screen.getByLabelText("What is it?"));
    await userEvent.type(screen.getByLabelText("What is it?"), "Laptop");
    await userEvent.click(screen.getByRole("button", { name: "Add the peer" }));
    const dialog = await screen.findByRole("dialog");
    await waitFor(() => expect(sent).toEqual(['preview {"name":"Laptop"}']));
    await userEvent.click(await within(dialog).findByRole("button", { name: "Apply" }));
    // The keys are made again when the change applies, so it's sent again.
    await waitFor(() =>
      expect(sent).toEqual(['preview {"name":"Laptop"}', 'apply {"name":"Laptop"}']),
    );
    expect(await screen.findByText("Laptop was added")).toBeInTheDocument();
    expect(screen.getByRole("img", { name: /QR code/ })).toHaveAttribute(
      "src",
      "data:image/png;base64,iVBORw0KGgo=",
    );
    expect(screen.getByText(/PrivateKey = SDH527/)).toBeInTheDocument();
    expect(
      screen.getByText(
        "This is shown once. Racksail keeps no copy, so save it or set the device up now.",
      ),
    ).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Done" }));
    expect(screen.queryByText(/PrivateKey = SDH527/)).not.toBeInTheDocument();
    expect(screen.getByLabelText("What is it?")).toHaveValue("");
  });

  it("sends a split tunnel's networks", async () => {
    const bodies: unknown[] = [];
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds }),
      "GET /api/v1/home/vpn-peers": () => json({ items: [] }),
      "POST /api/v1/home/vpns/vpn_01/peers": async (request) => {
        bodies.push(await request.json());
        return json({ changeSet: changeSet(), peer: "vpnpeer_03" });
      },
    });
    renderPart(Peers, { kind: "home.vpn", resource: vpn } as ResourceContext, api);
    expect(await screen.findByText("No peer yet")).toBeInTheDocument();
    await userEvent.type(screen.getByLabelText("What is it?"), "Tablet");
    await userEvent.click(screen.getByRole("combobox", { name: "What goes through the VPN" }));
    await userEvent.click(await screen.findByRole("option", { name: "Only the home network" }));
    await userEvent.type(
      screen.getByLabelText("Networks it reaches"),
      "192.168.1.0/24, 192.168.2.0/24",
    );
    await userEvent.click(screen.getByRole("button", { name: "Add the peer" }));
    await waitFor(() =>
      expect(bodies).toEqual([
        { name: "Tablet", tunnel: "split", routes: ["192.168.1.0/24", "192.168.2.0/24"] },
      ]),
    );
  });

  it("waits for the VPN's key before adding peers", async () => {
    const pending = resource("vpn_02", "home.vpn", { interface: "wg1" }, { phase: "applying" });
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds }),
      "GET /api/v1/home/vpn-peers": () => json({ items: [] }),
    });
    renderPart(Peers, { kind: "home.vpn", resource: pending } as ResourceContext, api);
    expect(await screen.findByText(/still being set up/)).toBeInTheDocument();
    await userEvent.type(screen.getByLabelText("What is it?"), "Phone");
    expect(screen.getByRole("button", { name: "Add the peer" })).toBeDisabled();
  });
});

describe("a peer's configuration", () => {
  it("shows it without the private key and gives the peer new keys", async () => {
    let rekeyed = 0;
    const api = fakeApi({
      "GET /api/v1/home/vpn-peers/vpnpeer_01/config": () =>
        json({
          config: "[Interface]\nPrivateKey = <the device's private key>\n",
          fileName: "ann-s-phone.conf",
        }),
      "POST /api/v1/home/vpn-peers/vpnpeer_01/rekey": (request) => {
        const dry = new URL(request.url).searchParams.get("dryRun") === "true";
        if (!dry) {
          rekeyed++;
        }
        const cs = changeSet({ title: "Give Ann's phone new keys", dryRun: dry });
        return dry
          ? json({ changeSet: cs, peer: "vpnpeer_01" })
          : json({ changeSet: cs, peer: "vpnpeer_01", config, fileName: "ann-s-phone.conf" }, 202);
      },
    });
    renderPart(Peer, { kind: "home.vpn_peer", resource: phone } as ResourceContext, api);
    expect(await screen.findByText(/the device's private key/)).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Make new keys" }));
    const dialog = await screen.findByRole("dialog");
    await userEvent.click(await within(dialog).findByRole("button", { name: "Apply" }));
    expect(await screen.findByText("Ann's phone has new keys")).toBeInTheDocument();
    expect(rekeyed).toBe(1);
    expect(screen.getByText(/PrivateKey = SDH527/)).toBeInTheDocument();
  });
});

describe("a UPS's readings", () => {
  it("says the power is out and when the server shuts down", async () => {
    const ups = resource(
      "ups_01",
      "home.ups",
      { name: "rack", connection: "usb", load: "server", shutdownAfter: 300 },
      { phase: "ready", onBattery: true, shutdownAt: "2026-10-20T09:35:00Z", reachable: true },
    );
    const api = fakeApi({
      "GET /api/v1/home/ups/ups_01/readings": () =>
        json({
          reachable: true,
          status: {
            flags: ["OB", "DISCHRG"],
            model: "Back-UPS RS 1500G",
            manufacturer: "American Power Conversion",
            batteryCharge: 87,
            batteryRuntime: 1500,
            load: 18,
            inputVoltage: 0,
            nominalPower: 865,
          },
        }),
    });
    renderPart(UPS, { kind: "home.ups", resource: ups } as ResourceContext, api);
    expect(await screen.findByText("The power is out")).toBeInTheDocument();
    expect(screen.getByText(/The server shuts down at/)).toBeInTheDocument();
    expect(screen.getByText("87%")).toBeInTheDocument();
    expect(screen.getByText("Discharging")).toBeInTheDocument();
    expect(screen.getByText("American Power Conversion Back-UPS RS 1500G")).toBeInTheDocument();
  });

  it("reads the UPS again when Racksail records a reading of it", async () => {
    const ups = resource(
      "ups_03",
      "home.ups",
      { name: "rack", connection: "usb", load: "server" },
      { phase: "ready", reachable: true },
    );
    let charge = 100;
    const api = fakeApi({
      "GET /api/v1/home/ups/ups_03/readings": () =>
        json({ reachable: true, status: { flags: ["OL"], batteryCharge: charge } }),
    });
    const { live, sources } = fakeLive();
    renderPart(UPS, { kind: "home.ups", resource: ups } as ResourceContext, api, live);
    expect(await screen.findByText("100%")).toBeInTheDocument();
    charge = 64;
    const stream = sources.find((source) => source.url.startsWith("/api/v1/resources/stream"));
    expect(stream).toBeDefined();
    act(() => {
      stream?.open();
      stream?.emit("notice", { op: "status", id: "ups_03", kind: "home.ups" });
    });
    expect(await screen.findByText("64%")).toBeInTheDocument();
  });

  it("says when NUT can't reach the UPS", async () => {
    const ups = resource(
      "ups_02",
      "home.ups",
      { name: "nas", connection: "network" },
      { phase: "ready" },
    );
    const api = fakeApi({
      "GET /api/v1/home/ups/ups_02/readings": () =>
        json({ reachable: false, error: "Connection refused" }),
    });
    renderPart(UPS, { kind: "home.ups", resource: ups } as ResourceContext, api);
    expect(await screen.findByText("NUT can't reach the UPS")).toBeInTheDocument();
    expect(screen.getByText("Connection refused")).toBeInTheDocument();
  });
});

describe("the mesh network", () => {
  const mesh = resource(
    "mesh_01",
    "home.mesh",
    { host: "mesh.example.com" },
    { phase: "ready", url: "https://mesh.example.com", nodes: 1, online: 1 },
  );

  it("lists the devices, approves the networks one offers and removes one", async () => {
    const calls: string[] = [];
    let nodes = [
      {
        id: 7,
        name: "laptop",
        user: "ann",
        addresses: ["100.64.0.1"],
        online: true,
        availableRoutes: ["192.168.1.0/24"],
        approvedRoutes: [],
      },
    ];
    const api = fakeApi({
      "GET /api/v1/home/mesh/nodes": () => json({ up: true, nodes, users: ["ann"] }),
      "PUT /api/v1/home/mesh/nodes/7/routes": async (request) => {
        calls.push(
          `routes ${JSON.stringify(await request.json())} ${request.headers.has("Idempotency-Key")}`,
        );
        nodes = [{ ...nodes[0], approvedRoutes: ["192.168.1.0/24"] } as (typeof nodes)[number]];
        return json({ done: true });
      },
      "DELETE /api/v1/home/mesh/nodes/7": () => {
        calls.push("remove");
        nodes = [];
        return json({ done: true });
      },
    });
    renderPart(MeshDevices, { kind: "home.mesh", resource: mesh } as ResourceContext, api);
    expect(await screen.findByText("laptop")).toBeInTheDocument();
    expect(
      screen.getByText("tailscale up --login-server https://mesh.example.com"),
    ).toBeInTheDocument();
    expect(screen.getByText("Offers 192.168.1.0/24")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Approve" }));
    expect(await screen.findByText("Routes 192.168.1.0/24")).toBeInTheDocument();
    expect(calls).toEqual(['routes {"routes":["192.168.1.0/24"]} true']);
    await userEvent.click(screen.getByRole("button", { name: "Remove laptop" }));
    await userEvent.click(await screen.findByRole("button", { name: "Remove the device" }));
    expect(await screen.findByText("No device has joined yet")).toBeInTheDocument();
    expect(calls).toEqual(['routes {"routes":["192.168.1.0/24"]} true', "remove"]);
  });

  it("makes a mesh user's key and shows it once with the command that joins a device", async () => {
    const ann = resource(
      "meshuser_01",
      "home.mesh_user",
      { name: "ann" },
      { phase: "ready", headscaleId: 1 },
    );
    const bodies: unknown[] = [];
    let keys: unknown[] = [];
    const api = fakeApi({
      "GET /api/v1/home/mesh-users/meshuser_01/keys": () => json({ keys }),
      "POST /api/v1/home/mesh-users/meshuser_01/keys": async (request) => {
        bodies.push(await request.json());
        keys = [{ id: 3, prefix: "hskey-auth", reusable: true, expires: "2026-10-22T09:00:00Z" }];
        return json({
          key: {
            id: 3,
            prefix: "hskey-auth",
            key: "hskey-auth-secretvalue",
            reusable: true,
            expires: "2026-10-22T09:00:00Z",
          },
          command:
            "tailscale up --login-server https://mesh.example.com --auth-key hskey-auth-secretvalue",
        });
      },
    });
    renderPart(MeshKeys, { kind: "home.mesh_user", resource: ann } as ResourceContext, api);
    expect(await screen.findByText("No key yet")).toBeInTheDocument();
    const hours = screen.getByLabelText("Works for, in hours");
    await userEvent.clear(hours);
    await userEvent.type(hours, "48");
    await userEvent.click(screen.getByLabelText("Several devices may join with it"));
    await userEvent.click(screen.getByRole("button", { name: "Make the key" }));
    expect(await screen.findByText(/--auth-key hskey-auth-secretvalue/)).toBeInTheDocument();
    expect(bodies).toEqual([{ hours: 48, reusable: true, ephemeral: false }]);
    await userEvent.click(screen.getByRole("button", { name: "Done" }));
    expect(screen.queryByText(/hskey-auth-secretvalue/)).not.toBeInTheDocument();
    expect(await screen.findByText("hskey-auth…")).toBeInTheDocument();
  });
});

describe("the sensors", () => {
  it("offers to set them up", async () => {
    const api = fakeApi({
      "GET /api/v1/home/sensor-readings": () =>
        json({ setUp: false, installed: false, readings: [], alerting: [] }),
    });
    renderPart(Sensors, {}, api);
    expect(await screen.findByText("The sensors aren't set up")).toBeInTheDocument();
  });

  it("shows the readings by chip with what is past its limit", async () => {
    const api = fakeApi({
      "GET /api/v1/home/sensor-readings": () =>
        json({
          setUp: true,
          installed: true,
          readings: [
            {
              chip: "coretemp-isa-0000",
              adapter: "ISA adapter",
              label: "Package id 0",
              type: "temperature",
              value: 48,
              max: 80,
              critical: 100,
            },
            { chip: "nct6775-isa-0290", label: "fan1", type: "fan", value: 1200 },
          ],
          alerting: [
            {
              chip: "coretemp-isa-0000",
              label: "Package id 0",
              type: "temperature",
              value: 48,
              limit: 40,
              since: "2026-10-20T09:00:00Z",
            },
          ],
        }),
    });
    renderPart(Sensors, {}, api);
    expect(await screen.findByRole("table", { name: "coretemp-isa-0000" })).toBeInTheDocument();
    expect(screen.getByText(/Package id 0 reads 48/)).toBeInTheDocument();
    expect(screen.getByText("1,200 RPM")).toBeInTheDocument();
    expect(screen.getByText("Past its limit")).toBeInTheDocument();
  });
});

describe("the sensor settings", () => {
  const sensorsKind = kinds.find((k) => k.name === "home.sensors");
  const readings = {
    setUp: true,
    installed: true,
    readings: [
      {
        chip: "coretemp-isa-0000",
        label: "Package id 0",
        type: "temperature",
        value: 48,
        max: 80,
        critical: 100,
      },
      { chip: "nct6798-isa-0290", label: "CPU fan", type: "fan", value: 1180, min: 300 },
    ],
    alerting: [],
  };

  it("reads limits as typed", () => {
    expect(typedNumber("")).toBeUndefined();
    expect(typedNumber(" 80 ")).toBe(80);
    expect(typedNumber("1,5")).toBe(1.5);
    expect(typedNumber("-5")).toBe(-5);
    expect(typedNumber("hot")).toBeNaN();
    expect(limitsProblem(undefined, undefined)).toBe("home.sensorSettings.noLimit");
    expect(limitsProblem(80, 90)).toBe("home.sensorSettings.order");
    expect(limitsProblem(Number.NaN, 1)).toBe("home.sensorSettings.badNumber");
    expect(limitsProblem(80, undefined)).toBeNull();
    expect(limitsProblem(90, 10)).toBeNull();
  });

  it("adds an alert on a sensor read now and saves the settings after their preview", async () => {
    expect(sensorsKind).toBeDefined();
    const sent: unknown[] = [];
    const saved = resource(
      "sensors_01",
      "home.sensors",
      { interval: 30, alerts: [{ chip: "nct6798-isa-0290", label: "CPU fan", below: 300 }] },
      { phase: "ready", installed: true },
    );
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds }),
      "GET /api/v1/home/sensors": () => json({ items: [saved] }),
      "GET /api/v1/home/sensor-readings": () => json(readings),
      "PUT /api/v1/home/sensors/sensors_01": async (request) => {
        const dry = new URL(request.url).searchParams.get("dryRun") === "true";
        sent.push({ dry, ...((await request.json()) as object) });
        return json(changeSet({ title: "Update the sensor settings", dryRun: dry }));
      },
      "POST /api/v1/changesets/chg_01jq0000000000000000000001/apply": () => {
        sent.push("apply");
        return json(changeSet({ dryRun: false, state: "applying" }), 202);
      },
    });
    renderPart(SensorSettings, {}, api, undefined, shellOnly);
    expect(await screen.findByText("CPU fan")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Preview the change" })).toBeDisabled();
    await userEvent.click(screen.getByRole("combobox", { name: "Sensor" }));
    await userEvent.click(
      await screen.findByRole("option", { name: /Package id 0 on coretemp-isa-0000/ }),
    );
    await userEvent.type(screen.getByLabelText("Above"), "85");
    await userEvent.click(screen.getByRole("button", { name: "Add the alert" }));
    expect(screen.getByText("Package id 0")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Preview the change" }));
    const dialog = await screen.findByRole("dialog");
    await waitFor(() => expect(sent).toHaveLength(1));
    expect(sent[0]).toEqual({
      dry: true,
      revision: 2,
      spec: {
        interval: 30,
        alerts: [
          { chip: "nct6798-isa-0290", label: "CPU fan", below: 300 },
          { chip: "coretemp-isa-0000", label: "Package id 0", above: 85 },
        ],
      },
    });
    await userEvent.click(await within(dialog).findByRole("button", { name: "Apply" }));
    await waitFor(() => expect(sent).toHaveLength(2));
    expect(sent[1]).toBe("apply");
  });

  it("says what is wrong with a new alert", async () => {
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds }),
      "GET /api/v1/home/sensors": () =>
        json({
          items: [resource("sensors_01", "home.sensors", {}, { phase: "ready", installed: true })],
        }),
      "GET /api/v1/home/sensor-readings": () => json(readings),
    });
    renderPart(SensorSettings, {}, api);
    expect(await screen.findByText("No alert of your own yet")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Add the alert" }));
    expect(screen.getByRole("alert")).toHaveTextContent("Choose the sensor the alert is about.");
    await userEvent.click(screen.getByRole("combobox", { name: "Sensor" }));
    await userEvent.click(await screen.findByRole("option", { name: /CPU fan/ }));
    await userEvent.type(screen.getByLabelText("Above"), "200");
    await userEvent.type(screen.getByLabelText("Below"), "300");
    await userEvent.click(screen.getByRole("button", { name: "Add the alert" }));
    expect(screen.getByRole("alert")).toHaveTextContent(
      "The lower limit has to be below the upper one.",
    );
    await userEvent.clear(screen.getByLabelText("How often to read them, in seconds"));
    await userEvent.type(screen.getByLabelText("How often to read them, in seconds"), "5");
    expect(screen.getByText("Give a whole number of seconds from 10 to 3600.")).toBeInTheDocument();
  });

  it("sets the sensors up when they aren't yet", async () => {
    const bodies: unknown[] = [];
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds }),
      "GET /api/v1/home/sensors": () => json({ items: [] }),
      "GET /api/v1/home/sensor-readings": () =>
        json({ setUp: false, installed: false, readings: [], alerting: [] }),
      "POST /api/v1/home/sensors": async (request) => {
        bodies.push(await request.json());
        return json(changeSet({ title: "Create sensor settings" }));
      },
    });
    renderPart(SensorSettings, {}, api);
    expect(await screen.findByText(/The sensors aren't set up yet/)).toBeInTheDocument();
    // Without readings, the sensor is named by hand.
    expect(screen.getByLabelText("Chip")).toBeInTheDocument();
    await userEvent.click(screen.getByRole("button", { name: "Set up the sensors" }));
    await screen.findByRole("dialog");
    await waitFor(() => expect(bodies).toEqual([{ spec: {}, scope: { level: "server" } }]));
  });
});

describe("a dynamic DNS name", () => {
  it("shows the records to make by hand while no zone here serves it", async () => {
    const name = resource(
      "ddns_01",
      "home.dynamic_dns",
      { name: "home.example.org", addresses: "ipv4" },
      {
        phase: "degraded",
        message: "This server serves no zone that home.example.org is in.",
        ipv4: "198.51.100.77",
        manual: [{ name: "home.example.org", type: "A", value: "198.51.100.77" }],
      },
    );
    const api = fakeApi({
      "GET /api/v1/home/public-address": () =>
        json({
          ipv4: { address: "198.51.100.77", source: "icanhazip.com" },
          ipv6: { error: "no IPv6 route" },
        }),
      "GET /api/v1/home/dns-providers": () => json({ providers: [] }),
    });
    renderPart(Address, { kind: "home.dynamic_dns", resource: name } as ResourceContext, api);
    expect(await screen.findByText("Records to make by hand")).toBeInTheDocument();
    expect(
      screen.getByText("This server serves no zone that home.example.org is in."),
    ).toBeInTheDocument();
    expect(await screen.findByText("no IPv6 route")).toBeInTheDocument();
  });
});

describe("who may use an app", () => {
  it("lists the people and how they may", async () => {
    const app = resource(
      "ssoapp_01",
      "home.sso_app",
      { name: "Wiki", upstream: "192.168.1.30:8080" },
      { phase: "ready" },
    );
    const api = fakeApi({
      "GET /api/v1/home/access": () =>
        json({
          permission: "home.sso_app.use",
          people: [
            { user: "user_01", username: "ann", name: "Ann", access: "granted" },
            { user: "user_02", username: "bob", access: "none" },
            { user: "user_03", username: "root", access: "admin" },
          ],
        }),
    });
    renderPart(Access, { kind: "home.sso_app", resource: app } as ResourceContext, api);
    expect(await screen.findByText("Given to them")).toBeInTheDocument();
    expect(screen.getByText("No access")).toBeInTheDocument();
    expect(screen.getByText("Through their role")).toBeInTheDocument();
    expect(screen.getByText(/home.sso_app.use/)).toBeInTheDocument();
  });
});

describe("giving an app to someone", () => {
  const app = resource(
    "ssoapp_01",
    "home.sso_app",
    { name: "Wiki", upstream: "192.168.1.30:8080" },
    { phase: "ready" },
  );
  const use: Grant = {
    role: "collaborator",
    scope: { level: "server" },
    object: "ssoapp_01",
    permissions: ["home.sso_app.use"],
  };

  it("adds a grant on the app alone, and takes only that away", () => {
    const account: Grant = { role: "owner", scope: { level: "account", id: "acct_01" } };
    expect(grantsWith([account], "ssoapp_01", "home.sso_app.use", true)).toEqual([account, use]);
    expect(grantsWith([account, use], "ssoapp_01", "home.sso_app.use", false)).toEqual([account]);
    // What else was given on the app stays.
    const more: Grant = { ...use, permissions: ["home.sso_app.use", "home.sso_app.update"] };
    expect(grantsWith([more], "ssoapp_01", "home.sso_app.use", false)).toEqual([
      { ...use, permissions: ["home.sso_app.update"] },
    ]);
    const reading: Grant = { role: "readonly", scope: { level: "server" }, object: "ssoapp_01" };
    const given: Grant = { ...reading, permissions: ["home.sso_app.use"] };
    expect(grantsWith([given], "ssoapp_01", "home.sso_app.use", false)).toEqual([reading]);
  });

  it("previews the change of their user, then applies it", async () => {
    const sent: unknown[] = [];
    let people = [{ user: "user_02", username: "bob", access: "none" }];
    const api = fakeApi({
      "GET /api/v1/home/access": () => json({ permission: "home.sso_app.use", people }),
      "GET /api/v1/core/users/user_02": () =>
        json({
          id: "user_02",
          kind: "core.user",
          scope: { level: "server" },
          revision: 4,
          generation: 2,
          spec: { username: "bob", grants: [] },
          status: { phase: "ready" },
        }),
      "PUT /api/v1/core/users/user_02": async (request) => {
        const dry = new URL(request.url).searchParams.get("dryRun") === "true";
        const body = (await request.json()) as { revision: number; spec: { grants: unknown } };
        sent.push({ dry, revision: body.revision, grants: body.spec.grants });
        if (!dry) {
          people = [{ user: "user_02", username: "bob", access: "granted" }];
        }
        return json(
          changeSet({ title: "Update bob", dryRun: dry, state: dry ? "planned" : "applying" }),
          dry ? 200 : 202,
        );
      },
    });
    renderPart(Access, { kind: "home.sso_app", resource: app } as ResourceContext, api);
    await userEvent.click(await screen.findByRole("button", { name: "Give bob access" }));
    const dialog = await screen.findByRole("dialog");
    expect(within(dialog).getByText("Let bob use Wiki")).toBeInTheDocument();
    await userEvent.click(await within(dialog).findByRole("button", { name: "Apply" }));
    await waitFor(() => expect(sent).toHaveLength(2));
    expect(sent).toEqual([
      { dry: true, revision: 4, grants: [use] },
      { dry: false, revision: 4, grants: [use] },
    ]);
    expect(await screen.findByText("Given to them")).toBeInTheDocument();
    expect(screen.getByRole("button", { name: "Take access away from bob" })).toBeInTheDocument();
  });
});

describe("app sign-in", () => {
  it("lists the apps behind sign-in and those that sign in with Racksail, with how to add each", async () => {
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds }),
      "GET /api/v1/home/sso-apps": () =>
        json({
          items: [
            resource(
              "ssoapp_01",
              "home.sso_app",
              { name: "Home Assistant", upstream: "192.168.1.20:8123", host: "ha.example.com" },
              { phase: "ready", url: "https://ha.example.com/", host: "ha.example.com" },
            ),
            resource(
              "ssoapp_02",
              "home.sso_app",
              { name: "Printer", upstream: "192.168.1.21:80" },
              { phase: "ready", port: 62000 },
            ),
          ],
        }),
      "GET /api/v1/home/oidc-clients": () =>
        json({
          items: [
            resource(
              "oidc_01",
              "home.oidc_client",
              {
                name: "Nextcloud",
                clientId: "nextcloud",
                redirectUris: ["https://cloud.example.com/apps/user_oidc/code"],
              },
              { phase: "ready" },
            ),
            resource(
              "oidc_02",
              "home.oidc_client",
              { name: "Phone app", clientId: "phone-app", public: true, redirectUris: ["app:/cb"] },
              { phase: "pending" },
            ),
          ],
        }),
      "GET /api/v1/home/oidc-provider": () =>
        json({
          issuer: "https://panel.example.com/api/v1/home/oidc",
          discovery: "https://panel.example.com/api/v1/home/oidc/.well-known/openid-configuration",
          authorization: "https://panel.example.com/api/v1/home/oidc/authorize",
          token: "https://panel.example.com/api/v1/home/oidc/oauth/token",
          userinfo: "https://panel.example.com/api/v1/home/oidc/userinfo",
          keys: "https://panel.example.com/api/v1/home/oidc/keys",
          endSession: "https://panel.example.com/api/v1/home/oidc/end_session",
          scopes: ["openid", "profile", "email", "groups"],
        }),
    });
    renderPart(SignIn, {}, api, undefined, shellOnly);
    expect(await screen.findByRole("link", { name: "Home Assistant" })).toHaveAttribute(
      "href",
      "/home/sso-apps/ssoapp_01",
    );
    expect(screen.getByRole("link", { name: "https://ha.example.com/" })).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "https://localhost:62000/" })).toHaveAttribute(
      "href",
      "https://localhost:62000/",
    );
    expect(screen.getByText("192.168.1.20:8123")).toBeInTheDocument();
    expect(await screen.findByText("nextcloud")).toBeInTheDocument();
    expect(screen.getByText("Its client secret")).toBeInTheDocument();
    expect(screen.getByText("PKCE, without a secret")).toBeInTheDocument();
    expect(
      await screen.findByText("https://panel.example.com/api/v1/home/oidc"),
    ).toBeInTheDocument();
    expect(screen.getByRole("link", { name: "Put an app behind sign-in" })).toHaveAttribute(
      "href",
      "/home/sso-apps/new",
    );
    expect(screen.getByRole("link", { name: "Add an app" })).toHaveAttribute(
      "href",
      "/home/oidc-clients/new",
    );
  });

  it("says what to do while no app is set up", async () => {
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds }),
      "GET /api/v1/home/sso-apps": () => json({ items: [] }),
      "GET /api/v1/home/oidc-clients": () => json({ items: [] }),
      "GET /api/v1/home/oidc-provider": () =>
        json({ issuer: "https://localhost/api/v1/home/oidc", scopes: [] }),
    });
    renderPart(SignIn, {}, api, undefined, shellOnly);
    expect(await screen.findByText("No app is behind sign-in yet")).toBeInTheDocument();
    expect(await screen.findByText("No app signs in with Racksail yet")).toBeInTheDocument();
  });
});

describe("confirming it's you for an app", () => {
  afterEach(() => {
    window.history.replaceState(null, "", "/");
  });

  it("goes on to the app's sign-in once the person confirmed, and back to the app without", async () => {
    window.history.replaceState(null, "", "/home/sign-in/confirm?id=sealed_sign-in");
    const confirm = vi.fn().mockResolvedValueOnce(false).mockResolvedValueOnce(true);
    const go = vi.fn();
    renderPart(Confirm, { confirm, go });
    const goOn = await screen.findByRole("button", { name: "Confirm and continue" });
    await userEvent.click(goOn);
    expect(confirm).toHaveBeenCalledTimes(1);
    expect(go).not.toHaveBeenCalled();
    await userEvent.click(goOn);
    await waitFor(() =>
      expect(go).toHaveBeenCalledWith("/api/v1/home/oidc/login?id=sealed_sign-in"),
    );
    await userEvent.click(screen.getByRole("button", { name: "Back to the app" }));
    expect(go).toHaveBeenLastCalledWith("/api/v1/home/oidc/login?id=sealed_sign-in&cancel=1");
  });

  it("only ever goes on to the provider's sign-in step", () => {
    expect(signInStep("a&b=c/../d")).toBe("/api/v1/home/oidc/login?id=a%26b%3Dc%2F..%2Fd");
  });

  it("says there is nothing to go on with when no sign-in sent the person", async () => {
    window.history.replaceState(null, "", "/home/sign-in/confirm");
    renderPart(Confirm, { confirm: vi.fn(), go: vi.fn() });
    expect(
      await screen.findByText(
        "There's no sign-in to go on with here. Start it again from the app.",
      ),
    ).toBeInTheDocument();
    expect(screen.queryByRole("button", { name: "Confirm and continue" })).not.toBeInTheDocument();
  });
});

describe("the module's first screen", () => {
  it("shows each feature with what to set up next", async () => {
    const lookup = vi.fn(() => json({ ipv4: { address: "203.0.113.10" }, ipv6: {} }));
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds }),
      "GET /api/v1/home/ups": () =>
        json({
          items: [
            resource(
              "ups_01",
              "home.ups",
              { name: "rack" },
              { phase: "ready", checkedAt: "2026-10-20T09:00:00Z", reachable: true, charge: 100 },
            ),
          ],
        }),
      "GET /api/v1/home/vpns": () => json({ items: [vpn] }),
      "GET /api/v1/home/vpn-peers": () => json({ items: [phone] }),
      "GET /api/v1/home/meshes": () => json({ items: [] }),
      "GET /api/v1/home/dynamic-dns": () => json({ items: [] }),
      "GET /api/v1/home/wake-devices": () =>
        json({
          items: [
            resource(
              "wake_01",
              "home.wake_device",
              { name: "Desktop", mac: "52:54:00:aa:bb:cc" },
              { phase: "ready" },
            ),
          ],
        }),
      "GET /api/v1/home/sso-apps": () => json({ items: [] }),
      "GET /api/v1/home/oidc-clients": () => json({ items: [] }),
      "GET /api/v1/home/sensor-readings": () =>
        json({ setUp: false, installed: false, readings: [], alerting: [] }),
      "GET /api/v1/home/public-address": lookup,
    });
    renderPart(Overview, {}, api, undefined, shellOnly);
    expect(await screen.findByText("rack")).toBeInTheDocument();
    expect(await screen.findByText("On line power, battery at 100%")).toBeInTheDocument();
    expect(screen.getByText("1 of 1 peer connected")).toBeInTheDocument();
    expect(screen.getByText("Desktop")).toBeInTheDocument();
    expect(await screen.findByText("No name is kept current yet.")).toBeInTheDocument();

    // An outside service tells the address the internet sees, so with no
    // name to keep current it's asked only when the person wants to know.
    expect(lookup).not.toHaveBeenCalled();
    await userEvent.click(
      screen.getByRole("button", { name: "Find the address the internet sees" }),
    );
    expect(
      await screen.findByText("The internet sees this server at 203.0.113.10."),
    ).toBeInTheDocument();
    expect(lookup).toHaveBeenCalledTimes(1);
    expect(
      screen.queryByRole("button", { name: "Find the address the internet sees" }),
    ).not.toBeInTheDocument();
  });

  it("finds the address the internet sees once a name is kept current", async () => {
    const lookup = vi.fn(() => json({ ipv4: { address: "203.0.113.10" }, ipv6: {} }));
    const none = () => json({ items: [] });
    const api = fakeApi({
      "GET /api/v1/kinds": () => json({ kinds }),
      "GET /api/v1/home/ups": none,
      "GET /api/v1/home/vpns": none,
      "GET /api/v1/home/vpn-peers": none,
      "GET /api/v1/home/meshes": none,
      "GET /api/v1/home/wake-devices": none,
      "GET /api/v1/home/sso-apps": none,
      "GET /api/v1/home/oidc-clients": none,
      "GET /api/v1/home/sensor-readings": () =>
        json({ setUp: false, installed: false, readings: [], alerting: [] }),
      "GET /api/v1/home/dynamic-dns": () =>
        json({
          items: [
            resource(
              "ddns_01",
              "home.dynamic_dns",
              { name: "home.example.org", addresses: "both" },
              { phase: "ready", ipv4: "203.0.113.10", ipv6: "2001:db8::10" },
            ),
          ],
        }),
      "GET /api/v1/home/public-address": lookup,
    });
    renderPart(Overview, {}, api, undefined, shellOnly);
    expect(
      await screen.findByText("The internet sees this server at 203.0.113.10."),
    ).toBeInTheDocument();
    expect(lookup).toHaveBeenCalledTimes(1);
    expect(screen.getByText(/Points at 203\.0\.113\.10, 2001:db8::10/)).toBeInTheDocument();
  });
});

describe("the module's home card", () => {
  it("says when the power is out, with words it loads itself", async () => {
    const api = fakeApi({
      "GET /api/v1/home/ups": () =>
        json({
          items: [
            resource("ups_01", "home.ups", { name: "rack" }, { onBattery: true, charge: 87.4 }),
          ],
        }),
      "GET /api/v1/home/vpn-peers": () => json({ items: [phone] }),
      "GET /api/v1/home/dynamic-dns": () => json({ items: [] }),
    });
    // The home screen shows it with no more than the shell has loaded.
    renderPart(HomeCard, {}, api, fakeLive().live, shellOnly);
    expect(
      await screen.findByText("The power is out: rack runs on its battery, at 87%."),
    ).toBeInTheDocument();
    expect(await screen.findByText("1 of 1 VPN peer is connected.")).toBeInTheDocument();
  });
});
