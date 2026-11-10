import { createIntl } from "react-intl";
import { describe, expect, it } from "vitest";
import { ApiError } from "@/lib/api/client";
import type { Machine, MachineSpec, TemplateSpec } from "./api";
import englishEntry from "./messages/en.json";
import englishRest from "./messages/rest/en.json";
import screens from "./screens/messages/en.json";
import type { Draft } from "./screens/new";
import { placeProblems, setsUp, stepOf } from "./screens/new";
import {
  cloneSpec,
  freeName,
  lines,
  machineName,
  nextDiskName,
  nextNicName,
  specFromTemplate,
  templateFromSpec,
  words,
} from "./wizard";
import { formatCPUs, hardwareProblems, parseCPUs } from "./wizard/hardware";
import { setupProblems } from "./wizard/setup";
import { importReady, offeredTemplates } from "./wizard/start";

const english = { ...englishEntry, ...englishRest };

const intl = createIntl({ locale: "en", messages: { ...english, ...screens } });

const debian: TemplateSpec = {
  name: "Debian 13",
  description: "Debian from its cloud image.",
  type: "vm",
  os: "linux",
  image: "debian/13/cloud",
  cpus: 2,
  memoryMB: 2048,
  diskGB: 20,
  network: "nat",
  firmware: { type: "uefi", secureBoot: true },
  cloudInit: {},
};

const windows: TemplateSpec = {
  name: "Windows 11",
  type: "vm",
  os: "windows",
  cpus: 4,
  memoryMB: 8192,
  diskGB: 64,
  network: "nat",
  firmware: { type: "uefi", secureBoot: true, tpm: true },
};

function machine(spec: Partial<MachineSpec>, id = "vm_01k0000000000000000000web1"): Machine {
  return {
    id,
    kind: "vms.machine",
    scope: { level: "server" },
    generation: 1,
    revision: 1,
    createdAt: "2026-10-01T10:00:00Z",
    updatedAt: "2026-10-01T10:00:00Z",
    spec: {
      name: "web1",
      type: "vm",
      source: { type: "image", image: "debian/13/cloud" },
      cpus: 2,
      memoryMB: 2048,
      disks: [{ name: "root", sizeGB: 20 }],
      state: "running",
      ...spec,
    },
  } as Machine;
}

function draft(spec: Partial<MachineSpec>, needs: string[] = []): Draft {
  return {
    spec: machine(spec).spec,
    owner: { level: "server" },
    origin: { kind: "template", title: "Debian 13", needs },
  };
}

describe("names", () => {
  it("turn anything into a machine's name", () => {
    expect(machineName("Windows 11")).toBe("windows-11");
    expect(machineName("  Home Assistant OS!  ")).toBe("home-assistant-os");
    expect(machineName("2024 backup")).toBe("vm-2024-backup");
    expect(machineName("")).toBe("vm");
    expect(machineName("a".repeat(80))).toHaveLength(63);
  });

  it("are free, with a number after them when taken", () => {
    const taken = new Set(["debian", "debian-2"]);
    expect(freeName("Debian", taken)).toBe("debian-3");
    expect(freeName("ubuntu", taken)).toBe("ubuntu");
  });

  it("of disks and network cards come next in line", () => {
    expect(nextDiskName([{ name: "root" }])).toBe("data");
    expect(nextDiskName([{ name: "root" }, { name: "data" }, { name: "data2" }])).toBe("data3");
    expect(nextNicName([{ name: "eth0" }, { name: "eth2" }])).toBe("eth1");
  });

  it("split typed lists", () => {
    expect(lines(" ssh-ed25519 AAAA a\n\n ssh-rsa BBBB b \n")).toEqual([
      "ssh-ed25519 AAAA a",
      "ssh-rsa BBBB b",
    ]);
    expect(words("nginx, git  htop\ncurl")).toEqual(["nginx", "git", "htop", "curl"]);
  });
});

describe("a machine from a template", () => {
  it("has the template's hardware, image, network card and cloud-init", () => {
    const s = specFromTemplate(debian, "debian");
    expect(s).toMatchObject({
      name: "debian",
      type: "vm",
      source: { type: "image", image: "debian/13/cloud" },
      cpus: 2,
      memoryMB: 2048,
      disks: [{ name: "root", sizeGB: 20 }],
      networks: [{ name: "eth0", mode: "nat" }],
      firmware: { type: "uefi", secureBoot: true },
      cloudInit: {},
      state: "running",
    });
    expect(setsUp(s)).toBe(true);
  });

  it("installs from media when the template has no image, with its drivers second", () => {
    const s = specFromTemplate({ ...windows, iso: "iso_win", drivers: "iso_virtio" }, "windows-11");
    expect(s.source).toEqual({ type: "empty" });
    expect(s.media).toEqual([{ iso: "iso_win", boot: true }, { iso: "iso_virtio" }]);
    expect(s.firmware).toEqual({ type: "uefi", secureBoot: true, tpm: true });
    expect(s.cloudInit).toBeUndefined();
    expect(setsUp(s)).toBe(false);
  });

  it("of a system container may run containers of its own", () => {
    const s = specFromTemplate(
      { ...debian, type: "container", firmware: {}, nesting: true },
      "box",
    );
    expect(s.firmware).toBeUndefined();
    expect(s.nesting).toBe(true);
  });

  it("is offered with the popular built-in templates first, then the saved ones", () => {
    const offered = offeredTemplates(
      [
        { id: "alpine", template: { ...debian, name: "Alpine" } },
        { id: "debian-13", popular: true, template: debian, needs: null },
      ],
      [
        {
          id: "vmtpl_01",
          kind: "vms.template",
          spec: { ...debian, name: "Web server" },
        } as never,
      ],
    );
    expect(offered.map((o) => o.key)).toEqual(["builtin:debian-13", "vmtpl_01", "builtin:alpine"]);
    expect(offered[1]?.saved).toBe(true);
  });
});

describe("a copy of a machine", () => {
  it("keeps the hardware but not what only one machine may have", () => {
    const source = machine({
      pci: [{ address: "0000:01:00.0", gpu: true }],
      usb: [{ vendorId: "10c4", productId: "ea60" }],
      cloudInit: { user: "ana" },
      storagePool: "pool_01",
      networks: [
        {
          name: "eth0",
          mode: "nat",
          mac: "10:66:6a:00:00:01",
          address: "10.64.0.20/24",
          forwards: [{ protocol: "tcp", port: 2222, toPort: 22 }],
        },
      ],
      media: [{ iso: "iso_tools" }],
    });
    const s = cloneSpec(source, "web1-copy", "before-upgrade");
    expect(s.name).toBe("web1-copy");
    expect(s.source).toEqual({ type: "clone", machine: source.id, snapshot: "before-upgrade" });
    expect(s.pci).toBeUndefined();
    expect(s.usb).toBeUndefined();
    expect(s.cloudInit).toBeUndefined();
    expect(s.storagePool).toBeUndefined();
    expect(s.networks).toEqual([{ name: "eth0", mode: "nat" }]);
    expect(s.media).toEqual([{ iso: "iso_tools" }]);
    expect(cloneSpec(source, "copy2").source).toEqual({ type: "clone", machine: source.id });
  });
});

describe("a template from a machine", () => {
  it("keeps what new machines start from", () => {
    const t = templateFromSpec(
      machine({
        networks: [{ name: "eth0", mode: "lan" }],
        cloudInit: { user: "ana", packages: ["nginx"] },
      }).spec,
      "Web server",
      "Nginx on Debian",
    );
    expect(t).toEqual({
      name: "Web server",
      description: "Nginx on Debian",
      type: "vm",
      image: "debian/13/cloud",
      cpus: 2,
      memoryMB: 2048,
      diskGB: 20,
      network: "lan",
      cloudInit: { user: "ana", packages: ["nginx"] },
    });
  });

  it("of a machine that installs from media names the media", () => {
    const t = templateFromSpec(
      machine({
        source: { type: "empty" },
        media: [{ iso: "iso_virtio" }, { iso: "iso_win", boot: true }],
        firmware: { type: "uefi", tpm: true },
      }).spec,
      "Windows",
    );
    expect(t.iso).toBe("iso_win");
    expect(t.drivers).toBe("iso_virtio");
    expect(t.image).toBeUndefined();
    expect(t.firmware).toEqual({ type: "uefi", tpm: true });
  });
});

describe("the hardware step", () => {
  it("reads and writes pinned CPUs", () => {
    expect(parseCPUs("0-3,8")).toEqual([0, 1, 2, 3, 8]);
    expect(parseCPUs("")).toEqual([]);
    expect(parseCPUs("3-1")).toBeNull();
    expect(parseCPUs("a")).toBeNull();
    expect(formatCPUs([8, 0, 1, 2, 3])).toBe("0-3,8");
  });

  it("finds what is wrong before the panel is asked", () => {
    const taken = new Set(["web1"]);
    const found = hardwareProblems(
      intl,
      draft({ name: "web1", cpus: 0, memoryMB: 100, disks: [{ name: "root", sizeGB: 0 }] }),
      taken,
      "0-1",
    );
    expect(Object.keys(found).sort()).toEqual(["cpuSet", "cpus", "disks.0", "memoryMB", "name"]);
    expect(found.name).toBe("web1 is already the name of another machine.");
    expect(hardwareProblems(intl, draft({ name: "Bad Name" }), taken, "").name).toBeDefined();
    expect(hardwareProblems(intl, draft({ name: "fine" }), taken, "0-1")).toEqual({});
    // An account's card gets the next address of the account's own
    // network when it leaves it out, and one it gives is checked.
    const nat = { name: "fine", networks: [{ name: "eth0", mode: "nat" as const }] };
    const account = { level: "account" as const, id: "acct_1" };
    expect(hardwareProblems(intl, draft(nat), taken, "")).toEqual({});
    expect(hardwareProblems(intl, { ...draft(nat), owner: account }, taken, "")).toEqual({});
    const bad = {
      name: "fine",
      networks: [{ name: "eth0", mode: "nat" as const, address: "10.64.4" }],
    };
    expect(hardwareProblems(intl, { ...draft(bad), owner: account }, taken, "")["networks.0"]).toBe(
      "Give an IPv4 address with its prefix, such as 10.64.0.20/24.",
    );
  });

  it("asks Windows for its media and drivers", () => {
    const needs = ["windows-media", "virtio-drivers"];
    const none = hardwareProblems(intl, draft({ name: "win" }, needs), new Set(), "");
    expect(none.media).toBe("Choose the installation media to boot from.");
    const boot = hardwareProblems(
      intl,
      draft({ name: "win", media: [{ iso: "iso_win", boot: true }] }, needs),
      new Set(),
      "",
    );
    expect(boot.media).toBe("Put the virtio drivers in the second CD drive.");
    const both = hardwareProblems(
      intl,
      draft({ name: "win", media: [{ iso: "iso_win", boot: true }, { iso: "iso_virtio" }] }, needs),
      new Set(),
      "",
    );
    expect(both.media).toBeUndefined();
  });
});

describe("the set-up step", () => {
  it("checks users, keys, packages and time zones", () => {
    expect(
      setupProblems(intl, {
        user: "Ana!",
        keys: "not a key",
        packages: "nginx Bad_Package",
        timezone: "mars",
        userData: "",
      }),
    ).toEqual({
      user: expect.any(String),
      keys: expect.any(String),
      packages: expect.any(String),
      timezone: expect.any(String),
    });
    expect(
      setupProblems(intl, {
        user: "ana",
        keys: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIGFw ana@laptop",
        packages: "nginx git",
        timezone: "Europe/Madrid",
        userData: "",
      }),
    ).toEqual({});
  });
});

describe("the panel's problems with a new machine", () => {
  it("lead to the step of the field they are about", () => {
    expect(stepOf("spec.name")).toBe("hardware");
    expect(stepOf("changes[0].spec.cloudInit.sshKeys[0]")).toBe("setup");
    expect(stepOf("spec.source.disks[0].path")).toBe("start");
    expect(stepOf("changes[1].spec.name")).toBe("review");
  });

  it("are read from the refusal without where the request put them", () => {
    const error = new ApiError(422, {
      type: "about:blank",
      code: "core.invalid",
      errors: [{ code: "core.bad_value", location: "body.spec.memoryMB", message: "too little" }],
    });
    expect(placeProblems(error)).toEqual([
      { code: "core.bad_value", location: "spec.memoryMB", message: "too little" },
    ]);
    expect(placeProblems(new Error("offline"))).toEqual([]);
  });
});

describe("an import", () => {
  it("is ready once every disk image can be imported", () => {
    const imported = {
      spec: machine({}).spec,
      disks: [{ path: "/mnt/user/domains/a/vdisk1.img", format: "raw" as const }],
    };
    expect(importReady(imported as never)).toBe(true);
    expect(
      importReady({
        ...imported,
        disks: [{ ...imported.disks[0], problem: "it isn't here" }],
      } as never),
    ).toBe(false);
    expect(importReady(null)).toBe(false);
  });
});
