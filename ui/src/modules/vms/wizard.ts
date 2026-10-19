import type { ISO, Machine, MachineSpec, NIC, TemplateSpec } from "./api";
import { list } from "./api";

/*
 * What the new machine wizard works out on its own: a machine's settings
 * from a template, a copy's from the machine it copies, a template's from
 * a machine's settings, and names nobody has. The panel checks all of it
 * again when the change is previewed.
 */

/** A machine's name as Incus and the guest's host name take it. */
export const namePattern = /^[a-z]([a-z0-9-]{0,61}[a-z0-9])?$/;

/** An SSH public key, as a .pub file or an authorized_keys line has it. */
export const sshKeyPattern =
  /^(ssh-(ed25519|rsa|dss)|ecdsa-sha2-nistp(256|384|521)|sk-(ssh-ed25519|ecdsa-sha2-nistp256)@openssh\.com) [A-Za-z0-9+/=]+( .*)?$/;

/** A user cloud-init makes on first boot. */
export const userPattern = /^[a-z_][a-z0-9_-]{0,31}$/;

/** A package's name, as apt and dnf take it. */
export const packagePattern = /^[a-z0-9][a-z0-9+.-]{0,99}$/;

/** Turns anything, such as a VM's name on another hypervisor, into a machine's name: "Windows 11" becomes windows-11. */
export function machineName(text: string): string {
  let name = text
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9-]+/g, "-")
    .replace(/-+/g, "-")
    .replace(/^-+|-+$/g, "");
  if (name === "" || !/^[a-z]/.test(name)) {
    name = `vm-${name}`.replace(/-+$/, "");
  }
  return name.slice(0, 63).replace(/-+$/, "");
}

/** A name nobody has yet: the name itself, or with -2, -3 and so on after it. */
export function freeName(base: string, taken: ReadonlySet<string>): string {
  const name = machineName(base);
  if (!taken.has(name)) {
    return name;
  }
  for (let i = 2; ; i++) {
    const suffix = `-${i}`;
    const next = `${name.slice(0, 63 - suffix.length).replace(/-+$/, "")}${suffix}`;
    if (!taken.has(next)) {
      return next;
    }
  }
}

/** The name the next disk takes: data, then data2, data3 and so on. */
export function nextDiskName(disks: readonly { name: string }[]): string {
  const names = new Set(disks.map((d) => d.name));
  if (!names.has("data")) {
    return "data";
  }
  for (let i = 2; ; i++) {
    if (!names.has(`data${i}`)) {
      return `data${i}`;
    }
  }
}

/** The name the next network card takes: eth0, eth1 and so on. */
export function nextNicName(nics: readonly { name: string }[]): string {
  const names = new Set(nics.map((n) => n.name));
  for (let i = 0; ; i++) {
    if (!names.has(`eth${i}`)) {
      return `eth${i}`;
    }
  }
}

/** The media a template's machines start with: its installation image to boot from, then its drivers. */
export function templateMedia(
  installer: string | undefined,
  drivers: string | undefined,
): NonNullable<MachineSpec["media"]> {
  const media: NonNullable<MachineSpec["media"]> = [];
  if (installer) {
    media.push({ iso: installer, boot: true });
  }
  if (drivers && drivers !== installer) {
    media.push({ iso: drivers });
  }
  return media;
}

/** A new machine's settings from a template, with the name it gets. */
export function specFromTemplate(t: TemplateSpec, name: string): MachineSpec {
  const vm = t.type === "vm";
  const network: NIC[] = t.network ? [{ name: "eth0", mode: t.network }] : [];
  const media = vm ? templateMedia(t.iso || undefined, t.drivers || undefined) : [];
  const image = t.image ?? "";
  return {
    name,
    ...(t.description ? { description: t.description } : {}),
    type: t.type,
    os: t.os ?? "",
    source: image ? { type: "image", image } : { type: vm ? "empty" : "image" },
    cpus: t.cpus,
    memoryMB: t.memoryMB,
    disks: [{ name: "root", sizeGB: t.diskGB }],
    networks: network,
    ...(vm ? { firmware: { type: "uefi", ...t.firmware } } : {}),
    ...(media.length > 0 ? { media } : {}),
    ...(image && t.cloudInit ? { cloudInit: { ...t.cloudInit } } : {}),
    ...(!vm && t.nesting ? { nesting: true } : {}),
    state: "running",
  };
}

/**
 * A copy's settings, from the machine it copies and the snapshot it is
 * made from: its hardware as it is, without what only one machine may
 * have, the server's devices, fixed addresses, forwarded ports and MAC
 * addresses, and without cloud-init, which ran on the first boot of what
 * it copies.
 */
export function cloneSpec(source: Machine, name: string, snapshot?: string): MachineSpec {
  const s = source.spec;
  const { pci: _pci, usb: _usb, cloudInit: _cloudInit, storagePool: _pool, ...rest } = s;
  return {
    ...rest,
    name,
    description: s.description ?? "",
    source: { type: "clone", machine: source.id, ...(snapshot ? { snapshot } : {}) },
    networks: list(s.networks).map(({ address: _a, forwards: _f, mac: _m, ...nic }) => nic),
    media: list(s.media),
    state: "running",
  };
}

/** A template's settings from a machine's, under a name of its own. */
export function templateFromSpec(s: MachineSpec, name: string, description?: string): TemplateSpec {
  const vm = s.type === "vm";
  const media = list(s.media);
  const boot = media.find((md) => md.boot) ?? (s.source.type === "empty" ? media[0] : undefined);
  const drivers = media.find((md) => md !== boot);
  const first = list(s.networks)[0];
  const cloud = s.source.type === "image" && s.cloudInit ? s.cloudInit : undefined;
  return {
    name,
    ...(description ? { description } : {}),
    type: s.type,
    ...(s.os ? { os: s.os } : {}),
    ...(s.source.type === "image" && s.source.image ? { image: s.source.image } : {}),
    ...(vm && s.source.type !== "image" && boot ? { iso: boot.iso } : {}),
    ...(vm && drivers ? { drivers: drivers.iso } : {}),
    cpus: s.cpus,
    memoryMB: s.memoryMB,
    diskGB: list(s.disks)[0]?.sizeGB ?? 20,
    ...(first ? { network: first.mode } : {}),
    ...(vm && s.firmware ? { firmware: s.firmware } : {}),
    ...(cloud ? { cloudInit: cloud } : {}),
    ...(!vm && s.nesting ? { nesting: true } : {}),
  };
}

/** The images of the library a machine may boot or read drivers from: ready, and its owner's or the server's. */
export function usableImages(isos: readonly ISO[]): ISO[] {
  return isos.filter((i) => !i.deletedAt && i.status?.phase === "ready");
}

/** Whether an image is Windows installation media with the virtio drivers put into it. */
export function hasDrivers(iso: ISO): boolean {
  return Boolean(iso.spec.drivers) && Boolean(iso.status?.prepared);
}

/** Splits text into lines with something on them, as lists of keys and packages are typed. */
export function lines(text: string): string[] {
  return text
    .split("\n")
    .map((l) => l.trim())
    .filter((l) => l !== "");
}

/** Splits a list of packages typed with spaces, commas or lines between them. */
export function words(text: string): string[] {
  return text
    .split(/[\s,]+/)
    .map((w) => w.trim())
    .filter((w) => w !== "");
}
