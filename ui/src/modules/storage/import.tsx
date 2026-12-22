import { Link, useNavigate } from "@tanstack/react-router";
import { Download, PackageOpen } from "lucide-react";
import { type FormEvent, type ReactNode, useId, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { createResource } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Checkbox } from "@/design/components/ui/choice";
import { DialogFooter } from "@/design/components/ui/dialog";
import { Alert, Badge } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { EmptyState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import { useStorageChange } from "./change";
import {
  freeDisks,
  type ImportCandidate,
  type InventoryDisk,
  type PoolDisk,
  type PoolSpec,
  useInventory,
  usePools,
  useZFS,
} from "./data";
import { DiskKind } from "./disks";
import { m } from "./ids";
import { KeyFields, keySecret } from "./key";
import { poolNamePattern } from "./new-pool";
import { base, Gate, ScreenHeader, Section, StorageScreen } from "./parts";

/** A name a pool may have, made from what the disks called it. */
function suggestedName(name: string | undefined, fallback: string): string {
  const cleaned = (name ?? "")
    .toLowerCase()
    .replace(/[^a-z0-9_]+/g, "_")
    .replace(/^_+|_+$/g, "");
  const start = cleaned === "" ? fallback : /^[a-z]/.test(cleaned) ? cleaned : `p${cleaned}`;
  return start.slice(0, 32);
}

/** The name, or the name with the first number after it that no pool has. */
function freeName(name: string, taken: (name: string) => boolean): string {
  let free = name;
  for (let i = 2; taken(free); i++) {
    free = `${name.slice(0, 32 - String(i).length)}${i}`;
  }
  return free;
}

/**
 * A name for disks that have none together: another server keeps its cache
 * on solid-state disks and its array on those that spin.
 */
function nameForDisks(disks: readonly (InventoryDisk | undefined)[]): string {
  const solid = disks.every((d) => d && !d.rotational && d.transport !== "usb");
  return solid ? "cache" : "array";
}

const fileSystems = new Set(["xfs", "ext4", "btrfs"]);
const arrayLevels = new Set(["raid1", "raid5", "raid6", "raid10"]);
const arrayFileSystems = new Set(["xfs", "ext4"]);
const zfsLayouts = new Set(["single", "mirror", "raidz1", "raidz2", "raidz3"]);

/** The pool that takes in an array, a ZFS pool or a Btrfs filesystem, as it is. */
function poolFor(candidate: ImportCandidate, name: string): PoolSpec | null {
  const disks: PoolDisk[] = (candidate.members ?? []).map((d) => ({
    serial: d.serial,
    ...(d.partition ? { partition: d.partition } : {}),
  }));
  switch (candidate.source) {
    case "mdadm":
      if (
        !candidate.uuid ||
        !arrayLevels.has(candidate.level ?? "") ||
        !arrayFileSystems.has(candidate.fsType ?? "")
      ) {
        return null;
      }
      return {
        name,
        type: "mdadm",
        layout: candidate.level as PoolSpec["layout"],
        fileSystem: candidate.fsType as PoolSpec["fileSystem"],
        disks,
        import: { source: "mdadm", arrayUuid: candidate.uuid },
        readOnly: true,
      };
    case "zfs":
      return {
        name,
        type: "zfs",
        ...(zfsLayouts.has(candidate.level ?? "")
          ? { layout: candidate.level as PoolSpec["layout"] }
          : {}),
        disks,
        import: { source: "zfs", zpool: candidate.name ?? name },
        readOnly: true,
      };
    case "btrfs":
      return { name, type: "btrfs", disks, import: { source: "btrfs" }, readOnly: true };
    case "disk":
      return null;
  }
}

/** The filesystems an encrypted disk holds once its container opens. */
const innerFileSystems = ["xfs", "btrfs", "ext4"] as const;

/**
 * Asks for the pool's name, and for encrypted disks their key and what
 * they hold, then previews taking the disks in.
 */
function NameForm({
  initial,
  fixed,
  encrypted = false,
  taken,
  build,
  preview,
  busy,
}: {
  initial: string;
  /** A ZFS pool keeps its name. */
  fixed: boolean;
  /** Some of the disks are encrypted, which takes their key. */
  encrypted?: boolean;
  taken: (name: string) => boolean;
  build: (name: string, inner: string) => PoolSpec | null;
  preview: (spec: PoolSpec, key?: string) => void;
  busy: boolean;
}) {
  const intl = useIntl();
  const [name, setName] = useState(initial);
  const [key, setKey] = useState<Uint8Array | null>(null);
  const [inner, setInner] = useState<string>("xfs");
  const valid = poolNamePattern.test(name);
  const error = !valid
    ? intl.formatMessage(fixed ? m("storage.import.zfsName") : m("storage.newPool.nameInvalid"))
    : taken(name)
      ? intl.formatMessage(m("storage.newPool.nameTaken"))
      : undefined;
  const submit = (event: FormEvent) => {
    event.preventDefault();
    const spec = build(name, inner);
    if (!error && spec && (!encrypted || key)) {
      preview(spec, encrypted && key ? keySecret(key) : undefined);
    }
  };
  return (
    <Form className="flex flex-col gap-4" onSubmit={submit}>
      <Field
        label={intl.formatMessage(m("storage.newPool.name"))}
        description={intl.formatMessage(m("storage.newPool.nameHelp"), {
          path: `/mnt/racksail/${name}`,
        })}
        error={error}
        check={error}
      >
        <Input
          value={name}
          readOnly={fixed}
          onChange={(e) => setName(e.target.value.toLowerCase())}
        />
      </Field>
      {encrypted ? (
        <>
          <KeyFields onChange={setKey} />
          <Field
            label={intl.formatMessage(m("storage.import.inner"))}
            description={intl.formatMessage(m("storage.import.innerHelp"))}
          >
            <Select value={inner} onValueChange={setInner}>
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {innerFileSystems.map((fs) => (
                  <SelectItem key={fs} value={fs}>
                    {fs}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </Field>
        </>
      ) : null}
      <Alert tone="info" title={intl.formatMessage(m("storage.import.readOnly"))}>
        {intl.formatMessage(m("storage.import.readOnlyHelp"))}
      </Alert>
      <DialogFooter>
        <Button type="submit" busy={busy}>
          {intl.formatMessage(m("storage.action.preview"))}
        </Button>
      </DialogFooter>
    </Form>
  );
}

/** Which disk it is: its model and kind, when the server has it, above its serial number. */
function DiskNamed({
  disk,
  serial,
  children,
}: {
  disk: InventoryDisk | undefined;
  serial: string;
  children: ReactNode;
}) {
  return (
    <>
      {disk ? (
        <span className="flex flex-wrap items-center gap-2">
          <span className="font-medium text-sm">{disk.model ?? disk.name}</span>
          <DiskKind disk={disk} />
        </span>
      ) : null}
      <span className="flex flex-wrap gap-x-2 text-xs">
        <span className="font-mono font-normal">{serial}</span>
        <span className="font-normal text-muted-foreground tabular-nums">{children}</span>
      </span>
    </>
  );
}

/** One array, ZFS pool or Btrfs filesystem found on the disks. */
function CandidateCard({
  candidate,
  disks,
  onTake,
  zfsAllowed,
}: {
  candidate: ImportCandidate;
  disks: ReadonlyMap<string, InventoryDisk>;
  onTake: () => void;
  zfsAllowed: boolean;
}) {
  const intl = useIntl();
  const f = useFormat();
  const allowed = usePermission();
  const usable = poolFor(candidate, "x") !== null;
  const source =
    candidate.source === "mdadm"
      ? m("storage.import.source.mdadm")
      : candidate.source === "zfs"
        ? m("storage.import.source.zfs")
        : m("storage.import.source.btrfs");
  return (
    <Card>
      <CardHeader className="gap-2">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <CardTitle>{candidate.name || candidate.uuid || intl.formatMessage(source)}</CardTitle>
          <span className="flex flex-wrap gap-2">
            <Badge variant="outline">{intl.formatMessage(source)}</Badge>
            {candidate.level ? <Badge variant="outline">{candidate.level}</Badge> : null}
            {candidate.fsType ? <Badge variant="outline">{candidate.fsType}</Badge> : null}
            {candidate.state === "degraded" ? (
              <Badge variant="warning">{intl.formatMessage(m("storage.health.degraded"))}</Badge>
            ) : null}
          </span>
        </div>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        <ul className="flex flex-col gap-2">
          {(candidate.members ?? []).map((d) => (
            <li key={d.device} className="flex flex-col gap-0.5">
              <DiskNamed disk={disks.get(d.serial)} serial={d.serial}>
                {f.bytes(d.sizeBytes)}
              </DiskNamed>
            </li>
          ))}
        </ul>
        {candidate.source === "zfs" && !zfsAllowed ? (
          <Alert tone="warning">{intl.formatMessage(m("storage.import.zfsNotAllowed"))}</Alert>
        ) : null}
        {candidate.source === "zfs" && !candidate.level ? (
          <Alert>{intl.formatMessage(m("storage.import.zfsFirst"))}</Alert>
        ) : null}
        {!usable ? (
          <Alert tone="warning">{intl.formatMessage(m("storage.import.unsupported"))}</Alert>
        ) : null}
        <div className="flex justify-end">
          <Button
            onClick={onTake}
            disabled={
              !usable ||
              !allowed("storage.pool.create") ||
              (candidate.source === "zfs" && !zfsAllowed)
            }
          >
            <Download aria-hidden="true" />
            {intl.formatMessage(m("storage.import.take"))}
          </Button>
        </div>
      </CardContent>
    </Card>
  );
}

function Import() {
  const intl = useIntl();
  const f = useFormat();
  const api = useApi();
  const navigate = useNavigate();
  const id = useId();
  const inventory = useInventory();
  const pools = usePools();
  const zfs = useZFS();
  const change = useStorageChange();
  const [data, setData] = useState<Record<string, boolean>>({});
  const [parity, setParity] = useState<Record<string, boolean>>({});
  const candidates = inventory.data?.candidates ?? [];
  const groups = candidates.filter((c) => c.source !== "disk");
  const single = candidates.filter((c) => c.source === "disk" && (c.members ?? []).length === 1);
  const parityChoices = freeDisks(inventory.data).filter(
    (d) => !single.some((c) => c.members?.[0]?.serial === d.serial),
  );
  const taken = (name: string) => pools.items.some((p) => p.spec.name === name);
  const disksBySerial = new Map((inventory.data?.disks ?? []).map((d) => [d.serial ?? "", d]));
  const zfsAllowed = zfs.data?.allowed ?? false;
  const kind = pools.kind;

  const launch = (
    title: string,
    initial: string,
    fixed: boolean,
    build: (name: string, inner: string) => PoolSpec | null,
    encrypted = false,
  ) => {
    if (!kind) {
      return;
    }
    change.launch({
      title,
      description: intl.formatMessage(m("storage.import.changeHelp")),
      form: (preview, busy) => (
        <NameForm
          initial={fixed ? initial : freeName(initial, taken)}
          fixed={fixed}
          encrypted={encrypted}
          taken={taken}
          build={build}
          busy={busy}
          preview={(spec, key) =>
            preview((options) =>
              createResource(
                api,
                kind,
                {
                  spec,
                  scope: { level: "server" },
                  ...(key ? { secrets: { encryptionKey: key } } : {}),
                },
                options,
              ),
            )
          }
        />
      ),
      onApplied: (applied) => {
        const created = applied.changes?.[0]?.id;
        void navigate({ to: created ? `${base}/pools/${created}` : `${base}/pools` });
      },
    });
  };

  const chosenData = single.filter((c) => data[c.members?.[0]?.serial ?? ""]);
  const chosenParity = parityChoices.filter((d) => parity[d.serial ?? ""]);
  // Encrypted disks open with the pool's key, and the parity disks of such
  // a pool are encrypted with it once the pool is writable.
  const encrypted = chosenData.some((c) => c.encrypted);
  const takeDisks = () => {
    const disks = (inner: string): PoolDisk[] => [
      ...chosenData.map((c, i) => {
        const member = c.members?.[0];
        return {
          serial: member?.serial ?? "",
          role: "data" as const,
          slot: `disk${i + 1}`,
          ...(member?.partition ? { partition: member.partition } : {}),
          ...(c.encrypted ? { encrypted: true } : {}),
          fileSystem: (fileSystems.has(c.fsType ?? "")
            ? c.fsType
            : inner) as PoolDisk["fileSystem"],
        };
      }),
      ...chosenParity.map((d, i) => ({
        serial: d.serial ?? "",
        role: "parity" as const,
        slot: i === 0 ? "parity" : `parity${i + 1}`,
        ...(encrypted ? { encrypted: true } : {}),
      })),
    ];
    const fsTypes = chosenData
      .map((c) => c.fsType)
      .filter((t): t is string => fileSystems.has(t ?? ""));
    launch(
      intl.formatMessage(m("storage.import.disksTitle"), {
        count: chosenData.length + chosenParity.length,
      }),
      nameForDisks(chosenData.map((c) => disksBySerial.get(c.members?.[0]?.serial ?? ""))),
      false,
      (name, inner) => ({
        name,
        type: "parity",
        fileSystem: (fsTypes[0] ?? inner) as PoolSpec["fileSystem"],
        disks: disks(inner),
        import: { source: chosenParity.length > 0 ? "unraid" : "disks" },
        readOnly: true,
      }),
      encrypted,
    );
  };

  return (
    <Gate
      pending={inventory.isPending || pools.pending}
      error={inventory.error ?? pools.error}
      failed={intl.formatMessage(m("storage.import.failed"))}
      onRetry={() => void inventory.refetch()}
    >
      <div className="mx-auto flex max-w-5xl flex-col gap-6">
        <ScreenHeader
          back={{ to: `${base}/pools`, label: intl.formatMessage(m("storage.pools.title")) }}
          title={intl.formatMessage(m("storage.import.title"))}
          description={intl.formatMessage(m("storage.import.description"))}
        />
        <Alert tone="info" title={intl.formatMessage(m("storage.import.safe"))}>
          {intl.formatMessage(m("storage.import.safeHelp"))}
        </Alert>
        {candidates.length === 0 ? (
          <EmptyState
            icon={PackageOpen}
            title={intl.formatMessage(m("storage.import.empty"))}
            description={intl.formatMessage(m("storage.import.emptyHelp"))}
            action={
              <Button asChild variant="outline">
                <Link to={`${base}/disks`}>
                  {intl.formatMessage(m("storage.overview.openDisks"))}
                </Link>
              </Button>
            }
          />
        ) : null}
        {groups.length > 0 ? (
          <Section
            title={intl.formatMessage(m("storage.import.groups"))}
            description={intl.formatMessage(m("storage.import.groupsHelp"))}
          >
            <div className="grid gap-4 md:grid-cols-2">
              {groups.map((c) => (
                <CandidateCard
                  key={`${c.source}-${c.uuid ?? c.name}`}
                  candidate={c}
                  disks={disksBySerial}
                  zfsAllowed={zfsAllowed}
                  onTake={() =>
                    launch(
                      intl.formatMessage(m("storage.import.takeTitle"), {
                        name: c.name || c.uuid || "",
                      }),
                      c.source === "zfs"
                        ? (c.name ?? "")
                        : suggestedName(c.name, c.source === "mdadm" ? "array" : "pool"),
                      c.source === "zfs",
                      (name) => poolFor(c, name),
                    )
                  }
                />
              ))}
            </div>
          </Section>
        ) : null}
        {single.length > 0 ? (
          <Section
            title={intl.formatMessage(m("storage.import.disks"))}
            description={intl.formatMessage(m("storage.import.disksHelp"))}
          >
            <Card>
              <CardContent className="flex flex-col gap-4">
                <ul
                  className="flex flex-col gap-2"
                  aria-label={intl.formatMessage(m("storage.import.dataDisks"))}
                >
                  {single.map((c) => {
                    const member = c.members?.[0];
                    const serial = member?.serial ?? "";
                    const check = `${id}-data-${serial}`;
                    return (
                      <li key={serial} className="flex items-center gap-3">
                        <Checkbox
                          id={check}
                          checked={data[serial] ?? false}
                          onCheckedChange={(v) =>
                            setData((cur) => ({ ...cur, [serial]: v === true }))
                          }
                        />
                        <Label htmlFor={check} className="flex flex-col items-start gap-0.5">
                          <DiskNamed disk={disksBySerial.get(serial)} serial={serial}>
                            {c.encrypted
                              ? intl.formatMessage(m("storage.import.diskEncrypted"), {
                                  size: f.bytes(member?.sizeBytes ?? 0),
                                })
                              : intl.formatMessage(m("storage.import.diskLine"), {
                                  size: f.bytes(member?.sizeBytes ?? 0),
                                  fs: c.fsType ?? "",
                                })}
                          </DiskNamed>
                        </Label>
                      </li>
                    );
                  })}
                </ul>
                {parityChoices.length > 0 ? (
                  <div className="flex flex-col gap-2">
                    <p className="font-medium text-sm">
                      {intl.formatMessage(m("storage.import.parityDisks"))}
                    </p>
                    <p className="text-muted-foreground text-xs">
                      {intl.formatMessage(m("storage.import.parityDisksHelp"))}
                    </p>
                    <ul className="flex flex-col gap-2">
                      {parityChoices.map((d) => {
                        const serial = d.serial ?? "";
                        const check = `${id}-parity-${serial}`;
                        return (
                          <li key={serial} className="flex items-center gap-3">
                            <Checkbox
                              id={check}
                              checked={parity[serial] ?? false}
                              onCheckedChange={(v) =>
                                setParity((cur) => ({ ...cur, [serial]: v === true }))
                              }
                            />
                            <Label htmlFor={check} className="flex flex-col items-start gap-0.5">
                              <DiskNamed disk={d} serial={serial}>
                                {f.bytes(d.sizeBytes)}
                              </DiskNamed>
                            </Label>
                          </li>
                        );
                      })}
                    </ul>
                  </div>
                ) : null}
                <div className="flex justify-end">
                  <Button onClick={takeDisks} disabled={chosenData.length === 0 || !kind}>
                    <Download aria-hidden="true" />
                    {intl.formatMessage(m("storage.import.takeDisks"), {
                      count: chosenData.length,
                    })}
                  </Button>
                </div>
              </CardContent>
            </Card>
          </Section>
        ) : null}
      </div>
      {change.dialog}
    </Gate>
  );
}

export default function ImportScreen() {
  return (
    <StorageScreen>
      <Import />
    </StorageScreen>
  );
}
