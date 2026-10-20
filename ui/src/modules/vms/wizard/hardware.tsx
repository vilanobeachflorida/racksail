import { Link } from "@tanstack/react-router";
import { Plus, Trash2 } from "lucide-react";
import { type ReactNode, useId, useState } from "react";
import { type IntlShape, useIntl } from "react-intl";
import { isOn, useModuleStates, usePermission } from "@/app/modules";
import { type Kind, resourceTitle } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Switch } from "@/design/components/ui/choice";
import {
  Alert,
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Input } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { useFormat } from "@/lib/format";
import {
  asISO,
  type Disk,
  type ISO,
  list,
  type MachineSpec,
  type NIC,
  type Owner,
  useHomeOwner,
} from "../api";
import { m } from "../m";
import type { Draft } from "../screens/new";
import { hasDrivers, namePattern, nextDiskName, nextNicName, usableImages } from "../wizard";

type Problems = Partial<Record<string, string>>;

/** Reads a set of CPU numbers such as 0-3,8 into its numbers; null when it isn't one. */
export function parseCPUs(text: string): number[] | null {
  const t = text.trim();
  if (t === "") {
    return [];
  }
  if (!/^\d{1,4}(-\d{1,4})?(,\d{1,4}(-\d{1,4})?)*$/.test(t)) {
    return null;
  }
  const out: number[] = [];
  for (const part of t.split(",")) {
    const [lo, hi] = part.split("-").map((n) => Number.parseInt(n, 10));
    const a = lo ?? 0;
    const b = hi ?? a;
    if (b < a || b - a > 1024) {
      return null;
    }
    for (let i = a; i <= b; i++) {
      if (!out.includes(i)) {
        out.push(i);
      }
    }
  }
  return out.sort((x, y) => x - y);
}

/** CPU numbers as people write them, with runs as ranges: 0-3,8. */
export function formatCPUs(cpus: readonly number[]): string {
  const sorted = [...new Set(cpus)].sort((a, b) => a - b);
  const parts: string[] = [];
  for (let i = 0; i < sorted.length; ) {
    let j = i;
    while (j + 1 < sorted.length && sorted[j + 1] === (sorted[j] ?? 0) + 1) {
      j++;
    }
    parts.push(j > i ? `${sorted[i]}-${sorted[j]}` : `${sorted[i]}`);
    i = j + 1;
  }
  return parts.join(",");
}

/** What is wrong with a new machine's hardware, by field, before the panel is asked. */
export function hardwareProblems(
  intl: IntlShape,
  draft: Draft,
  taken: ReadonlySet<string>,
  pinned: string,
): Problems {
  const s = draft.spec;
  const out: Problems = {};
  if (!namePattern.test(s.name)) {
    out.name = intl.formatMessage(m("vms.wizard.nameBad"));
  } else if (taken.has(s.name)) {
    out.name = intl.formatMessage(m("vms.wizard.nameTaken"), { name: s.name });
  }
  if (!Number.isInteger(s.cpus) || s.cpus < 1 || s.cpus > 256) {
    out.cpus = intl.formatMessage(m("vms.wizard.cpusBad"));
  }
  if (!Number.isInteger(s.memoryMB) || s.memoryMB < 128 || s.memoryMB > 4194304) {
    out.memoryMB = intl.formatMessage(m("vms.wizard.memoryBad"));
  } else if (s.hugepages && s.memoryMB % 2 !== 0) {
    out.memoryMB = intl.formatMessage(m("vms.wizard.memoryHugepages"));
  }
  list(s.disks).forEach((d, i) => {
    if (!Number.isInteger(d.sizeGB) || d.sizeGB < 1 || d.sizeGB > 65536) {
      out[`disks.${i}`] = intl.formatMessage(m("vms.wizard.diskBad"));
    } else if (s.type === "container" && i > 0 && !/^\/[^\s]+$/.test(d.path ?? "")) {
      out[`disks.${i}`] = intl.formatMessage(m("vms.wizard.diskPathBad"));
    }
  });
  list(s.networks).forEach((n, i) => {
    if (n.address && !/^\d{1,3}(\.\d{1,3}){3}\/\d{1,2}$/.test(n.address)) {
      out[`networks.${i}`] = intl.formatMessage(m("vms.wizard.addressBad"));
    } else if (draft.owner.level === "account" && !n.address) {
      out[`networks.${i}`] = intl.formatMessage(m("vms.wizard.addressNeeded"));
    }
    if (n.vlan !== undefined && (n.vlan < 0 || n.vlan > 4094)) {
      out[`networks.${i}`] = intl.formatMessage(m("vms.wizard.vlanBad"));
    }
  });
  const cpus = parseCPUs(pinned);
  if (cpus === null) {
    out.cpuSet = intl.formatMessage(m("vms.wizard.pinBad"));
  } else if (cpus.length > 0 && cpus.length !== s.cpus) {
    out.cpuSet = intl.formatMessage(m("vms.wizard.pinCount"), { count: s.cpus });
  }
  const needs = draft.origin.kind === "template" ? draft.origin.needs : [];
  const media = list(s.media);
  if (needs.includes("windows-media") && !media.some((md) => md.boot)) {
    out.media = intl.formatMessage(m("vms.wizard.needsMedia"));
  } else if (needs.includes("virtio-drivers") && media.length < 2) {
    out.media = intl.formatMessage(m("vms.wizard.needsDrivers"));
  }
  return out;
}

function Section({
  title,
  description,
  children,
}: {
  title: string;
  description?: string;
  children: ReactNode;
}) {
  return (
    <Card>
      <CardHeader>
        <CardTitle>{title}</CardTitle>
        {description ? <CardDescription>{description}</CardDescription> : null}
      </CardHeader>
      <CardContent className="flex flex-col gap-4">{children}</CardContent>
    </Card>
  );
}

/** A switch with its label and help, as settings that turn on and off read. */
function Toggle({
  label,
  help,
  checked,
  disabled,
  onChange,
}: {
  label: string;
  help?: string;
  checked: boolean;
  disabled?: boolean;
  onChange: (on: boolean) => void;
}) {
  const id = useId();
  return (
    <div className="flex items-start gap-3">
      <Switch id={id} checked={checked} disabled={disabled ?? false} onCheckedChange={onChange} />
      <div className="flex flex-col gap-0.5">
        <Label htmlFor={id}>{label}</Label>
        {help ? <p className="text-muted-foreground text-xs">{help}</p> : null}
      </div>
    </div>
  );
}

function intOf(text: string): number {
  const n = Number.parseInt(text, 10);
  return Number.isNaN(n) ? 0 : n;
}

/** The installation media and drivers a virtual machine starts with, from the library. */
function MediaFields({
  draft,
  images,
  problem,
  onChange,
}: {
  draft: Draft;
  images: ISO[];
  problem: string | undefined;
  onChange: (spec: MachineSpec) => void;
}) {
  const intl = useIntl();
  const s = draft.spec;
  const media = list(s.media);
  const boot = media.find((md) => md.boot)?.iso ?? "";
  const drivers = media.find((md) => !md.boot)?.iso ?? "";
  const needs = draft.origin.kind === "template" ? draft.origin.needs : [];
  const windows = needs.includes("windows-media");
  const installers = images.filter((i) => (windows ? i.spec.os === "windows" : true));
  const driverImages = images.filter((i) => i.spec.os !== "windows" && i.spec.os !== "linux");
  const set = (bootISO: string, driversISO: string) => {
    const next: NonNullable<MachineSpec["media"]> = [];
    if (bootISO) {
      next.push({ iso: bootISO, boot: true });
    }
    if (driversISO && driversISO !== bootISO) {
      next.push({ iso: driversISO });
    }
    onChange({ ...s, media: next });
  };
  const missing =
    (windows && installers.length === 0) ||
    (needs.includes("virtio-drivers") && driverImages.length === 0);
  return (
    <>
      {missing ? (
        <Alert
          tone="warning"
          title={intl.formatMessage(m("vms.wizard.mediaMissing"))}
          actions={
            <Button asChild variant="outline" size="sm">
              <Link to="/vms/isos">{intl.formatMessage(m("vms.nav.isos"))}</Link>
            </Button>
          }
        >
          {intl.formatMessage(
            windows ? m("vms.wizard.mediaMissingWindows") : m("vms.wizard.mediaMissingHelp"),
          )}
        </Alert>
      ) : null}
      <div className="grid gap-4 md:grid-cols-2">
        <Field
          label={intl.formatMessage(m("vms.wizard.bootMedia"))}
          description={intl.formatMessage(
            windows ? m("vms.wizard.bootMediaWindows") : m("vms.wizard.bootMediaHelp"),
          )}
          error={problem}
        >
          <Select value={boot || "none"} onValueChange={(v) => set(v === "none" ? "" : v, drivers)}>
            <SelectTrigger>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="none">{intl.formatMessage(m("vms.wizard.noMedia"))}</SelectItem>
              {installers.map((i) => (
                <SelectItem key={i.id} value={i.id}>
                  {hasDrivers(i)
                    ? intl.formatMessage(m("vms.wizard.withDrivers"), { name: i.spec.name })
                    : i.spec.name}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </Field>
        <Field
          label={intl.formatMessage(m("vms.wizard.driversMedia"))}
          description={intl.formatMessage(m("vms.wizard.driversMediaHelp"))}
        >
          <Select value={drivers || "none"} onValueChange={(v) => set(boot, v === "none" ? "" : v)}>
            <SelectTrigger>
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="none">{intl.formatMessage(m("vms.wizard.noMedia"))}</SelectItem>
              {driverImages.map((i) => (
                <SelectItem key={i.id} value={i.id}>
                  {i.spec.name}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </Field>
      </div>
    </>
  );
}

function DiskRows({
  spec,
  problems,
  onChange,
}: {
  spec: MachineSpec;
  problems: Problems;
  onChange: (spec: MachineSpec) => void;
}) {
  const intl = useIntl();
  const vm = spec.type === "vm";
  const disks = list(spec.disks);
  const set = (i: number, d: Partial<Disk>) =>
    onChange({ ...spec, disks: disks.map((x, j) => (j === i ? { ...x, ...d } : x)) });
  const minimum = (i: number) =>
    spec.source.type === "import" ? Math.max(1, disks[i]?.sizeGB ?? 1) : 1;
  return (
    <fieldset className="flex flex-col gap-3">
      <legend className="mb-1 font-medium text-sm">
        {intl.formatMessage(m("vms.wizard.disks"))}
      </legend>
      {disks.map((d, i) => (
        <div key={d.name} className="flex flex-wrap items-end gap-2">
          <Field
            label={intl.formatMessage(
              i === 0 ? m("vms.wizard.rootDisk") : m("vms.wizard.dataDisk"),
              { name: d.name },
            )}
            className="w-40"
            error={problems[`disks.${i}`]}
          >
            <Input
              type="number"
              inputMode="numeric"
              min={minimum(i)}
              max={65536}
              value={d.sizeGB}
              onChange={(e) => set(i, { sizeGB: intOf(e.target.value) })}
            />
          </Field>
          {vm ? (
            <Field label={intl.formatMessage(m("vms.wizard.bus"))} className="w-44">
              <Select
                value={d.bus || "virtio-scsi"}
                onValueChange={(bus) => set(i, { bus: bus as Disk["bus"] })}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {(["virtio-scsi", "virtio-blk", "nvme"] as const).map((b) => (
                    <SelectItem key={b} value={b}>
                      {intl.formatMessage(m(`vms.bus.${b}`))}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </Field>
          ) : i > 0 ? (
            <Field
              label={intl.formatMessage(m("vms.wizard.mountPath"))}
              className="min-w-44 flex-1"
            >
              <Input
                value={d.path ?? ""}
                spellCheck={false}
                className="font-mono"
                onChange={(e) => set(i, { path: e.target.value })}
              />
            </Field>
          ) : null}
          {i > 0 && spec.source.type !== "import" ? (
            <Button
              variant="ghost"
              size="icon"
              aria-label={intl.formatMessage(m("vms.wizard.removeDisk"), { name: d.name })}
              onClick={() => onChange({ ...spec, disks: disks.filter((_, j) => j !== i) })}
            >
              <Trash2 aria-hidden="true" />
            </Button>
          ) : null}
        </div>
      ))}
      {disks.length < 16 && spec.source.type !== "import" ? (
        <Button
          variant="outline"
          size="sm"
          className="self-start"
          onClick={() => {
            const name = nextDiskName(disks);
            onChange({
              ...spec,
              disks: [...disks, { name, sizeGB: 20, ...(vm ? {} : { path: `/${name}` }) }],
            });
          }}
        >
          <Plus aria-hidden="true" />
          {intl.formatMessage(m("vms.wizard.addDisk"))}
        </Button>
      ) : null}
    </fieldset>
  );
}

function NicRows({
  spec,
  account,
  problems,
  onChange,
}: {
  spec: MachineSpec;
  /** Whether the machine is an account's, whose cards reach the network through NAT only. */
  account: boolean;
  problems: Problems;
  onChange: (spec: MachineSpec) => void;
}) {
  const intl = useIntl();
  const nics = list(spec.networks);
  const set = (i: number, n: NIC) =>
    onChange({ ...spec, networks: nics.map((x, j) => (j === i ? n : x)) });
  return (
    <div className="flex flex-col gap-3">
      {nics.length === 0 ? (
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("vms.wizard.noNetworks"))}
        </p>
      ) : null}
      {nics.map((n, i) => (
        <div key={n.name} className="flex flex-col gap-2 rounded-lg border border-border p-3">
          <div className="flex flex-wrap items-end gap-2">
            <Field
              label={intl.formatMessage(m("vms.wizard.nicMode"), { name: n.name })}
              className="min-w-56 flex-1"
              error={problems[`networks.${i}`]}
            >
              <Select
                value={n.mode}
                onValueChange={(mode) => {
                  const { uplink: _u, vlan: _v, address: _a, forwards: _f, ...rest } = n;
                  set(i, { ...rest, mode: mode as NIC["mode"] });
                }}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {(account ? (["nat"] as const) : (["nat", "lan", "isolated"] as const)).map(
                    (mode) => (
                      <SelectItem key={mode} value={mode}>
                        {intl.formatMessage(m(`vms.network.${mode}`))}
                      </SelectItem>
                    ),
                  )}
                </SelectContent>
              </Select>
            </Field>
            {n.mode === "lan" ? (
              <>
                <Field label={intl.formatMessage(m("vms.wizard.uplink"))} className="w-40">
                  <Input
                    value={n.uplink ?? ""}
                    spellCheck={false}
                    className="font-mono"
                    onChange={(e) => set(i, { ...n, uplink: e.target.value.trim() })}
                  />
                </Field>
                <Field label={intl.formatMessage(m("vms.wizard.vlan"))} className="w-28">
                  <Input
                    type="number"
                    inputMode="numeric"
                    min={0}
                    max={4094}
                    value={n.vlan ?? 0}
                    onChange={(e) => set(i, { ...n, vlan: intOf(e.target.value) })}
                  />
                </Field>
              </>
            ) : (
              <Field label={intl.formatMessage(m("vms.wizard.address"))} className="w-48">
                <Input
                  value={n.address ?? ""}
                  spellCheck={false}
                  className="font-mono"
                  placeholder={intl.formatMessage(m("vms.wizard.addressExample"))}
                  onChange={(e) => set(i, { ...n, address: e.target.value.trim() })}
                />
              </Field>
            )}
            <Button
              variant="ghost"
              size="icon"
              aria-label={intl.formatMessage(m("vms.wizard.removeNic"), { name: n.name })}
              onClick={() => onChange({ ...spec, networks: nics.filter((_, j) => j !== i) })}
            >
              <Trash2 aria-hidden="true" />
            </Button>
          </div>
          <p className="text-muted-foreground text-xs">
            {intl.formatMessage(m(`vms.network.${n.mode}Help`))}
          </p>
        </div>
      ))}
      {nics.length < 8 ? (
        <Button
          variant="outline"
          size="sm"
          className="self-start"
          onClick={() =>
            onChange({ ...spec, networks: [...nics, { name: nextNicName(nics), mode: "nat" }] })
          }
        >
          <Plus aria-hidden="true" />
          {intl.formatMessage(m("vms.wizard.addNic"))}
        </Button>
      ) : null}
    </div>
  );
}

/** Who a new machine belongs to: the server, or one of the accounts. */
function OwnerField({
  kinds,
  owner,
  onChange,
}: {
  kinds: readonly Kind[];
  owner: Owner;
  onChange: (owner: Owner) => void;
}) {
  const intl = useIntl();
  const accountKind = kinds.find((k) => k.name === "core.account");
  const accounts = useResourceList(accountKind);
  const items = accounts.data?.items ?? [];
  if (!accountKind || items.length === 0) {
    return null;
  }
  return (
    <Field
      label={intl.formatMessage(m("vms.wizard.owner"))}
      description={intl.formatMessage(m("vms.wizard.ownerHelp"))}
    >
      <Select
        value={owner.level === "account" && owner.id ? owner.id : "server"}
        onValueChange={(v) =>
          onChange(v === "server" ? { level: "server" } : { level: "account", id: v })
        }
      >
        <SelectTrigger>
          <SelectValue />
        </SelectTrigger>
        <SelectContent>
          <SelectItem value="server">{intl.formatMessage(m("vms.wizard.ownerServer"))}</SelectItem>
          {items.map((a) => (
            <SelectItem key={a.id} value={a.id}>
              {resourceTitle(accountKind, a)}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
    </Field>
  );
}

/**
 * The second step of a new machine: its name, owner, CPUs, memory, disks,
 * installation media, network cards, firmware, whether it starts, and the
 * settings that need more care, folded away.
 */
export function HardwareStep({
  kinds,
  isoKind,
  draft,
  taken,
  problems: serverProblems,
  onChange,
  onBack,
  onNext,
}: {
  kinds: readonly Kind[];
  isoKind: Kind;
  draft: Draft;
  taken: ReadonlySet<string>;
  problems: readonly { location?: string }[];
  onChange: (draft: Draft) => void;
  onBack: (() => void) | undefined;
  onNext: () => void;
}) {
  const intl = useIntl();
  const f = useFormat();
  const states = useModuleStates();
  const allowed = usePermission();
  const home = useHomeOwner();
  const isos = useResourceList(isoKind);
  const poolKind = kinds.find((k) => k.name === "storage.pool");
  const storage = isOn(states, "storage") && poolKind !== undefined;
  const pools = useResourceList(storage ? poolKind : undefined);
  const [pinned, setPinned] = useState(() => formatCPUs(list(draft.spec.cpuSet)));
  const [tried, setTried] = useState(false);
  const s = draft.spec;
  const vm = s.type === "vm";
  const own = draft.owner.level === "server";
  const set = (spec: MachineSpec) => onChange({ ...draft, spec });
  const problems = tried ? hardwareProblems(intl, draft, taken, pinned) : {};
  const images = usableImages((isos.data?.items ?? []).map(asISO)).filter(
    (i) =>
      i.scope.level === "server" ||
      (draft.owner.level === "account" && i.scope.id === draft.owner.id),
  );
  const needsMedia =
    vm &&
    (s.source.type === "empty" ||
      (draft.origin.kind === "template" && draft.origin.needs.length > 0));
  const showOwner =
    home.level === "server" && draft.origin.kind !== "clone" && allowed("core.account.read");
  // The pinned CPUs go into the draft as numbers once they read as some.
  const savePinned = () => {
    const cpus = parseCPUs(pinned);
    if (cpus) {
      const { cpuSet: _c, ...rest } = s;
      set(cpus.length > 0 ? { ...rest, cpuSet: cpus } : rest);
    }
  };
  const next = () => {
    setTried(true);
    if (Object.keys(hardwareProblems(intl, draft, taken, pinned)).length > 0) {
      return;
    }
    savePinned();
    onNext();
  };
  // What the panel said is wrong with this step, as the alert above lists it, also marks the fields.
  const marked = new Set(
    serverProblems.map(
      (p) => (p.location ?? "").replace(/^(changes\[\d+\]\.)?spec\./, "").split(/[.[]/)[0],
    ),
  );
  return (
    <div className="flex flex-col gap-6">
      <Section title={intl.formatMessage(m("vms.wizard.machine"))}>
        <div className="grid gap-4 md:grid-cols-2">
          <Field
            label={intl.formatMessage(m("vms.wizard.name"))}
            description={intl.formatMessage(m("vms.wizard.nameHelp"))}
            error={
              problems.name ??
              (marked.has("name") ? intl.formatMessage(m("vms.wizard.seeAbove")) : undefined)
            }
          >
            <Input
              value={s.name}
              spellCheck={false}
              autoComplete="off"
              onChange={(e) => set({ ...s, name: e.target.value.trim().toLowerCase() })}
            />
          </Field>
          <Field label={intl.formatMessage(m("vms.wizard.descriptionField"))}>
            <Input
              value={s.description ?? ""}
              onChange={(e) => set({ ...s, description: e.target.value })}
            />
          </Field>
          {showOwner ? (
            <OwnerField
              kinds={kinds}
              owner={draft.owner}
              onChange={(owner) => {
                if (owner.level === "server") {
                  onChange({ ...draft, owner });
                  return;
                }
                // An account's machine has none of what the server keeps to
                // itself, and its cards reach the network through NAT.
                const { pci: _p, usb: _u, cpuSet: _c, storagePool: _s, ...rest } = s;
                const networks = list(s.networks).map((n) => {
                  if (n.mode === "nat") return n;
                  const { uplink: _l, vlan: _v, ...card } = n;
                  return { ...card, mode: "nat" as const };
                });
                setPinned("");
                onChange({ ...draft, owner, spec: { ...rest, networks, hugepages: false } });
              }}
            />
          ) : null}
        </div>
      </Section>
      <Section title={intl.formatMessage(m("vms.wizard.hardware"))}>
        <div className="grid gap-4 md:grid-cols-2">
          <Field label={intl.formatMessage(m("vms.wizard.cpus"))} error={problems.cpus}>
            <Input
              type="number"
              inputMode="numeric"
              min={1}
              max={256}
              value={s.cpus}
              onChange={(e) => set({ ...s, cpus: intOf(e.target.value) })}
            />
          </Field>
          <Field
            label={intl.formatMessage(m("vms.wizard.memory"))}
            description={intl.formatMessage(m("vms.wizard.memoryHelp"), {
              size: f.bytes(Math.max(0, s.memoryMB) * 1048576, { binary: true }),
            })}
            error={problems.memoryMB}
          >
            <Input
              type="number"
              inputMode="numeric"
              min={128}
              step={128}
              value={s.memoryMB}
              onChange={(e) => set({ ...s, memoryMB: intOf(e.target.value) })}
            />
          </Field>
        </div>
        <DiskRows spec={s} problems={problems} onChange={set} />
        {vm ? (
          <div className="flex flex-col gap-3">
            <Field label={intl.formatMessage(m("vms.wizard.firmware"))} className="max-w-xs">
              <Select
                value={s.firmware?.type || "uefi"}
                onValueChange={(type) =>
                  set({
                    ...s,
                    firmware: type === "bios" ? { type: "bios" } : { ...s.firmware, type: "uefi" },
                  })
                }
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="uefi">{intl.formatMessage(m("vms.wizard.uefi"))}</SelectItem>
                  <SelectItem value="bios">{intl.formatMessage(m("vms.wizard.bios"))}</SelectItem>
                </SelectContent>
              </Select>
            </Field>
            <Toggle
              label={intl.formatMessage(m("vms.wizard.secureBoot"))}
              help={intl.formatMessage(m("vms.wizard.secureBootHelp"))}
              checked={Boolean(s.firmware?.secureBoot)}
              disabled={s.firmware?.type === "bios"}
              onChange={(on) => set({ ...s, firmware: { ...s.firmware, secureBoot: on } })}
            />
            <Toggle
              label={intl.formatMessage(m("vms.wizard.tpm"))}
              help={intl.formatMessage(m("vms.wizard.tpmHelp"))}
              checked={Boolean(s.firmware?.tpm)}
              disabled={s.firmware?.type === "bios"}
              onChange={(on) => set({ ...s, firmware: { ...s.firmware, tpm: on } })}
            />
          </div>
        ) : null}
      </Section>
      {needsMedia ? (
        <Section
          title={intl.formatMessage(m("vms.wizard.media"))}
          description={intl.formatMessage(m("vms.wizard.mediaHelp"))}
        >
          <MediaFields draft={draft} images={images} problem={problems.media} onChange={set} />
        </Section>
      ) : null}
      <Section
        title={intl.formatMessage(m("vms.wizard.network"))}
        description={intl.formatMessage(m("vms.wizard.networkHelp"))}
      >
        <NicRows
          spec={s}
          account={draft.owner.level === "account"}
          problems={problems}
          onChange={set}
        />
      </Section>
      <Section title={intl.formatMessage(m("vms.wizard.running"))}>
        <Toggle
          label={intl.formatMessage(m("vms.wizard.startNow"))}
          help={intl.formatMessage(m("vms.wizard.startNowHelp"))}
          checked={s.state === "running"}
          onChange={(on) => set({ ...s, state: on ? "running" : "stopped" })}
        />
        <Toggle
          label={intl.formatMessage(m("vms.wizard.autostart"))}
          help={intl.formatMessage(m("vms.wizard.autostartHelp"))}
          checked={Boolean(s.autostart?.enabled)}
          onChange={(on) => set({ ...s, autostart: { ...s.autostart, enabled: on } })}
        />
        {s.autostart?.enabled ? (
          <div className="grid gap-4 md:grid-cols-2">
            <Field
              label={intl.formatMessage(m("vms.wizard.order"))}
              description={intl.formatMessage(m("vms.wizard.orderHelp"))}
            >
              <Input
                type="number"
                inputMode="numeric"
                min={0}
                max={100}
                value={s.autostart.order ?? 0}
                onChange={(e) =>
                  set({ ...s, autostart: { ...s.autostart, order: intOf(e.target.value) } })
                }
              />
            </Field>
            <Field
              label={intl.formatMessage(m("vms.wizard.delay"))}
              description={intl.formatMessage(m("vms.wizard.delayHelp"))}
            >
              <Input
                type="number"
                inputMode="numeric"
                min={0}
                max={600}
                value={s.autostart.delaySeconds ?? 0}
                onChange={(e) =>
                  set({ ...s, autostart: { ...s.autostart, delaySeconds: intOf(e.target.value) } })
                }
              />
            </Field>
          </div>
        ) : null}
      </Section>
      <Collapsible>
        <CollapsibleTrigger>{intl.formatMessage(m("vms.wizard.advanced"))}</CollapsibleTrigger>
        <CollapsibleContent className="mt-3">
          <Section
            title={intl.formatMessage(m("vms.wizard.advanced"))}
            description={intl.formatMessage(m("vms.wizard.advancedHelp"))}
          >
            {own ? (
              <Field
                label={intl.formatMessage(m("vms.wizard.pin"))}
                description={intl.formatMessage(m("vms.wizard.pinHelp"))}
                error={problems.cpuSet}
                className="max-w-sm"
              >
                <Input
                  value={pinned}
                  spellCheck={false}
                  className="font-mono"
                  onChange={(e) => setPinned(e.target.value)}
                />
              </Field>
            ) : (
              <p className="text-muted-foreground text-sm">
                {intl.formatMessage(m("vms.wizard.serverOnly"))}
              </p>
            )}
            {vm && own ? (
              <Toggle
                label={intl.formatMessage(m("vms.wizard.hugepages"))}
                help={intl.formatMessage(m("vms.wizard.hugepagesHelp"))}
                checked={Boolean(s.hugepages)}
                disabled={Boolean(s.liveMigration)}
                onChange={(on) => set({ ...s, hugepages: on })}
              />
            ) : null}
            {vm ? (
              <Toggle
                label={intl.formatMessage(m("vms.wizard.liveMigration"))}
                help={intl.formatMessage(m("vms.wizard.liveMigrationHelp"))}
                checked={Boolean(s.liveMigration)}
                disabled={Boolean(s.hugepages)}
                onChange={(on) => set({ ...s, liveMigration: on })}
              />
            ) : (
              <Toggle
                label={intl.formatMessage(m("vms.wizard.nesting"))}
                help={intl.formatMessage(m("vms.wizard.nestingHelp"))}
                checked={Boolean(s.nesting)}
                onChange={(on) => set({ ...s, nesting: on })}
              />
            )}
            {storage && own && poolKind ? (
              <Field
                label={intl.formatMessage(m("vms.wizard.pool"))}
                description={intl.formatMessage(m("vms.wizard.poolHelp"))}
                className="max-w-sm"
              >
                <Select
                  value={s.storagePool || "system"}
                  onValueChange={(v) => {
                    const { storagePool: _p, ...rest } = s;
                    set(v === "system" ? rest : { ...rest, storagePool: v });
                  }}
                >
                  <SelectTrigger>
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="system">
                      {intl.formatMessage(m("vms.wizard.poolSystem"))}
                    </SelectItem>
                    {(pools.data?.items ?? []).map((p) => (
                      <SelectItem key={p.id} value={p.id}>
                        {resourceTitle(poolKind, p)}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              </Field>
            ) : null}
          </Section>
        </CollapsibleContent>
      </Collapsible>
      <div className="flex justify-between gap-2">
        {onBack ? (
          <Button
            variant="outline"
            onClick={() => {
              savePinned();
              onBack();
            }}
          >
            {intl.formatMessage(m("vms.wizard.back"))}
          </Button>
        ) : (
          <span />
        )}
        <Button onClick={next}>{intl.formatMessage(m("vms.wizard.next"))}</Button>
      </div>
    </div>
  );
}
