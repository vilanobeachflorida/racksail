import { Link, useNavigate, useParams } from "@tanstack/react-router";
import {
  ArrowLeftRight,
  FolderOpen,
  Hammer,
  KeyRound,
  Layers,
  LockOpen,
  Pencil,
  Plus,
  RefreshCw,
  ScanSearch,
  Trash2,
  Truck,
  Wrench,
} from "lucide-react";
import { type FormEvent, type ReactNode, useId, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { deleteResource, runAction, updateResource } from "@/app/screens/resources/api";
import { Sparkline } from "@/design/components/charts/sparkline";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { RadioGroup, RadioGroupItem } from "@/design/components/ui/choice";
import { DialogFooter } from "@/design/components/ui/dialog";
import { Alert, Badge, Progress } from "@/design/components/ui/display";
import { Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { EmptyState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { joinDetails } from "@/design/words";
import { useApi } from "@/lib/api/context";
import { codedText } from "@/lib/coded";
import { useFormat } from "@/lib/format";
import { type Previewer, type Sender, useStorageChange } from "./change";
import {
  freeDisks,
  type InventoryDisk,
  kindNames,
  layouts,
  type Pool,
  type PoolDevice,
  type PoolSpec,
  type PoolStatus,
  useDisks,
  useInventory,
  useOne,
  usePools,
  useVolumes,
} from "./data";
import { PoolFolders } from "./folders";
import { m } from "./ids";
import { KeyFields, keySecret } from "./key";
import {
  base,
  Fact,
  Facts,
  Gate,
  HealthDot,
  layoutHelp,
  layoutMessages,
  layoutName,
  ProblemList,
  ScreenHeader,
  Section,
  StorageScreen,
  TypeBadge,
  UsageBar,
} from "./parts";
import { ForecastLine, RedundancyLine } from "./pool-card";
import { purposeMessages, VolumeSpace } from "./volumes";

const stateVariant: Record<
  PoolDevice["state"],
  "success" | "warning" | "danger" | "info" | "neutral"
> = {
  online: "success",
  rebuilding: "info",
  spare: "neutral",
  faulty: "danger",
  missing: "danger",
  pending: "neutral",
  removing: "info",
};

const stateMessages: Record<PoolDevice["state"], ReturnType<typeof m>> = {
  online: m("storage.device.online"),
  rebuilding: m("storage.device.rebuilding"),
  spare: m("storage.device.spare"),
  faulty: m("storage.device.faulty"),
  missing: m("storage.device.missing"),
  pending: m("storage.device.pending"),
  removing: m("storage.device.removing"),
};

/** The problems a disk that failed or went missing makes, which replacing it sets right. */
const lostDisks = new Set(["degraded", "disks_missing", "faulted"]);

/** Picks one of the disks nothing uses, for a disk to add or to rebuild onto. */
function DiskChoice({
  disks,
  value,
  onChange,
  label,
}: {
  disks: InventoryDisk[];
  value: string;
  onChange: (serial: string) => void;
  label: string;
}) {
  const intl = useIntl();
  const f = useFormat();
  const id = useId();
  if (disks.length === 0) {
    return (
      <Alert tone="info" title={intl.formatMessage(m("storage.newPool.noDisks"))}>
        {intl.formatMessage(m("storage.newPool.noDisksHelp"))}
      </Alert>
    );
  }
  return (
    <RadioGroup
      aria-label={label}
      value={value}
      onValueChange={onChange}
      className="flex flex-col gap-2"
    >
      {disks.map((d) => (
        <div key={d.serial} className="flex items-start gap-3 rounded-md border border-border p-2">
          <RadioGroupItem id={`${id}-${d.serial}`} value={d.serial ?? ""} className="mt-1" />
          <Label htmlFor={`${id}-${d.serial}`} className="flex flex-col items-start gap-0.5">
            <span className="font-medium">{d.model ?? d.name}</span>
            <span className="font-normal text-muted-foreground text-xs">
              {intl.formatMessage(m("storage.newPool.diskLine"), {
                size: f.bytes(d.sizeBytes),
                serial: d.serial ?? "",
                name: d.name,
              })}
            </span>
          </Label>
        </div>
      ))}
    </RadioGroup>
  );
}

/** Asks which disk joins the pool, and as what. */
function AddDiskForm({
  pool,
  disks,
  send,
  preview,
  busy,
}: {
  pool: Pool;
  disks: InventoryDisk[];
  send: (serial: string, role: string) => Sender;
  preview: Previewer;
  busy: boolean;
}) {
  const intl = useIntl();
  const id = useId();
  const [serial, setSerial] = useState(disks[0]?.serial ?? "");
  const [role, setRole] = useState("data");
  const roles =
    pool.spec.type === "parity"
      ? ["data", "parity"]
      : pool.spec.type === "mdadm"
        ? ["data", "spare"]
        : [];
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (serial) {
      preview(send(serial, role), serial);
    }
  };
  return (
    <Form className="flex flex-col gap-4" onSubmit={submit}>
      <DiskChoice
        disks={disks}
        value={serial}
        onChange={setSerial}
        label={intl.formatMessage(m("storage.pool.chooseDisk"))}
      />
      {roles.length > 0 ? (
        <div className="flex flex-col gap-2">
          <p id={`${id}-role`} className="font-medium text-sm">
            {intl.formatMessage(m("storage.pool.joinAs"))}
          </p>
          <RadioGroup
            aria-labelledby={`${id}-role`}
            value={role}
            onValueChange={setRole}
            className="flex gap-4"
          >
            {roles.map((r) => (
              <div key={r} className="flex items-center gap-2">
                <RadioGroupItem id={`${id}-${r}`} value={r} />
                <Label htmlFor={`${id}-${r}`}>
                  {intl.formatMessage(
                    r === "parity"
                      ? m("storage.role.parity")
                      : r === "spare"
                        ? m("storage.role.spare")
                        : m("storage.role.data"),
                  )}
                </Label>
              </div>
            ))}
          </RadioGroup>
        </div>
      ) : null}
      {serial ? (
        <Alert tone="danger" title={intl.formatMessage(m("storage.pool.addErases"), { serial })}>
          {intl.formatMessage(m("storage.pool.addErasesHelp"))}
        </Alert>
      ) : null}
      {/* Without a disk to add there's nothing to preview, as the choice says. */}
      {disks.length > 0 ? (
        <DialogFooter>
          <Button type="submit" busy={busy}>
            {intl.formatMessage(m("storage.action.preview"))}
          </Button>
        </DialogFooter>
      ) : null}
    </Form>
  );
}

/** Asks which new disk takes a disk's place. */
function ReplaceForm({
  serial,
  disks,
  send,
  preview,
  busy,
}: {
  serial: string;
  disks: InventoryDisk[];
  send: (withSerial: string) => Sender;
  preview: Previewer;
  busy: boolean;
}) {
  const intl = useIntl();
  const [choice, setChoice] = useState(disks[0]?.serial ?? "");
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (choice) {
      preview(send(choice), choice);
    }
  };
  return (
    <Form className="flex flex-col gap-4" onSubmit={submit}>
      <p className="text-sm">{intl.formatMessage(m("storage.pool.replaceWith"), { serial })}</p>
      <DiskChoice
        disks={disks}
        value={choice}
        onChange={setChoice}
        label={intl.formatMessage(m("storage.pool.chooseDisk"))}
      />
      {choice ? (
        <Alert
          tone="danger"
          title={intl.formatMessage(m("storage.pool.addErases"), { serial: choice })}
        >
          {intl.formatMessage(m("storage.pool.replaceErasesHelp"))}
        </Alert>
      ) : null}
      {disks.length > 0 ? (
        <DialogFooter>
          <Button type="submit" busy={busy}>
            {intl.formatMessage(m("storage.action.preview"))}
          </Button>
        </DialogFooter>
      ) : null}
    </Form>
  );
}

/** Asks which layout a Btrfs pool converts to. */
function BalanceForm({
  pool,
  send,
  preview,
  busy,
}: {
  pool: Pool;
  send: (layout: string) => Sender;
  preview: Previewer;
  busy: boolean;
}) {
  const intl = useIntl();
  const id = useId();
  const data = (pool.spec.disks ?? []).filter((d) => (d.role ?? "data") === "data").length;
  const [layout, setLayout] = useState<string>(pool.spec.layout ?? "single");
  // Converting to the layout it has rewrites what keeps fewer copies.
  const mixed = (pool.status?.problems ?? []).includes("mixed_profiles");
  const submit = (event: FormEvent) => {
    event.preventDefault();
    preview(send(layout));
  };
  return (
    <Form className="flex flex-col gap-4" onSubmit={submit}>
      <RadioGroup
        aria-label={intl.formatMessage(m("storage.pool.balance"))}
        value={layout}
        onValueChange={setLayout}
        className="flex flex-col gap-3"
      >
        {Object.entries(layouts.btrfs).map(([l, min]) => (
          <div key={l} className="flex items-start gap-3">
            <RadioGroupItem
              id={`${id}-${l}`}
              value={l}
              disabled={data < (min ?? 1)}
              className="mt-0.5"
            />
            <Label htmlFor={`${id}-${l}`} className="flex flex-col items-start gap-0.5">
              <span>{intl.formatMessage(layoutMessages[l] ?? m("storage.layout.single"))}</span>
              <span className="font-normal text-muted-foreground text-xs">
                {intl.formatMessage(layoutHelp[l] ?? m("storage.layout.single.help"))}
              </span>
            </Label>
          </div>
        ))}
      </RadioGroup>
      <DialogFooter>
        <Button type="submit" busy={busy} disabled={layout === pool.spec.layout && !mixed}>
          {intl.formatMessage(m("storage.action.preview"))}
        </Button>
      </DialogFooter>
    </Form>
  );
}

/**
 * How far along something that runs on the pool is: a bar, and in words, with
 * how long the rest takes once that is known.
 */
function RunProgress({
  label,
  percent,
  minutesLeft = 0,
  after,
}: {
  /** What runs, for whoever can't see the bar. */
  label: string;
  /** Undefined while nothing says how far it is. */
  percent: number | undefined;
  minutesLeft?: number | undefined;
  /** What to say after that. */
  after?: string | undefined;
}) {
  const intl = useIntl();
  const f = useFormat();
  let words: string | undefined;
  if (percent !== undefined) {
    const done = f.percent(percent / 100, 0);
    if (minutesLeft >= 120) {
      const count = Math.round(minutesLeft / 60);
      words = intl.formatMessage(m("storage.pool.progressHours"), { percent: done, count });
    } else if (minutesLeft > 0) {
      const count = minutesLeft;
      words = intl.formatMessage(m("storage.pool.progressMinutes"), { percent: done, count });
    } else {
      words = intl.formatMessage(m("storage.pool.progress"), { percent: done });
    }
  }
  const says = [words, after].filter(Boolean).join(" ");
  return (
    <div className="flex flex-col gap-1.5 pt-1">
      <Progress value={percent} aria-label={label} />
      {says ? <p className="text-sm">{says}</p> : null}
    </div>
  );
}

type Parity = NonNullable<PoolStatus["parity"]>;
type ParityRun = NonNullable<Parity["progress"]>;
type Repaired = NonNullable<Parity["repaired"]>;
type SnapraidFiles = Repaired["unrecoverable"];

/** How far a run of a parity pool's is, by what SnapRAID does in it. */
function runOf(parity: Parity | undefined, run: ParityRun["run"]): ParityRun | undefined {
  return parity?.progress?.run === run ? parity.progress : undefined;
}

/** Files SnapRAID named, each with the disk it is on, and how many more there are. */
function SnapraidFileList({ files, suffix = "" }: { files: SnapraidFiles; suffix?: string }) {
  const intl = useIntl();
  const listed = files.files ?? [];
  const more = files.count - listed.length;
  return (
    <>
      <ul className="flex flex-col gap-1 text-sm">
        {listed.map((file) => (
          <li key={`${file.disk}/${file.path}`} className="flex flex-wrap items-baseline gap-x-2">
            <span className="break-all font-mono">
              {file.path}
              {suffix}
            </span>
            <span className="text-muted-foreground text-xs">{file.disk}</span>
          </li>
        ))}
      </ul>
      {more > 0 ? (
        <p className="text-muted-foreground text-xs">
          {intl.formatMessage(m("storage.pool.damagedMore"), { count: more })}
        </p>
      ) : null}
    </>
  );
}

/**
 * Whether the last repair renamed files it couldn't repair and nothing
 * found damage since, so the server holds a repair back until a sync takes
 * those files for deleted.
 */
function renamedSinceSync(parity: Parity): boolean {
  const r = parity.repaired;
  if (!r || r.stopped || r.failed || r.unrecoverable.count === 0) {
    return false;
  }
  return (
    !parity.damaged || new Date(parity.damaged.checked).getTime() <= new Date(r.finished).getTime()
  );
}

/**
 * The blocks a parity pool's sync or scrub found damaged, by the files
 * that hold them, and the repair that rewrites them from parity: while it
 * runs, and how the last one went.
 */
function ParityDamage({ parity, onRepair }: { parity: Parity; onRepair?: () => void }) {
  const intl = useIntl();
  const f = useFormat();
  const running = parity.repair === "running";
  const damaged = parity.damaged;
  const repaired = parity.repaired;
  const syncFirst = renamedSinceSync(parity);
  let found: string | null = null;
  if (parity.errors > 0 && syncFirst) {
    found = intl.formatMessage(m("storage.pool.damagedAfterRepair"), { count: parity.errors });
  } else if (parity.errors > 0 && !damaged) {
    found = intl.formatMessage(m("storage.pool.damagedUnknown"), { count: parity.errors });
  } else if (parity.errors > 0 && damaged) {
    const when = f.relative(new Date(damaged.checked));
    found =
      damaged.files.count > 0
        ? intl.formatMessage(m("storage.pool.damagedFiles"), { count: damaged.files.count, when })
        : intl.formatMessage(m("storage.pool.damagedNoFiles"), { count: parity.errors, when });
  }
  return (
    <>
      {running || found ? (
        <section className="flex flex-col gap-2 border-border border-t pt-3">
          <h3 className="font-medium text-sm">{intl.formatMessage(m("storage.pool.damaged"))}</h3>
          {running ? (
            <>
              <p className="text-sm">{intl.formatMessage(m("storage.pool.repairRunning"))}</p>
              {parity.progress ? (
                <RunProgress
                  label={intl.formatMessage(m("storage.pool.damaged"))}
                  percent={parity.progress.percent}
                  minutesLeft={parity.progress.minutesLeft}
                  after={
                    runOf(parity, "check")
                      ? intl.formatMessage(m("storage.pool.repairChecking"))
                      : undefined
                  }
                />
              ) : null}
            </>
          ) : (
            <>
              <p className="text-sm">{found}</p>
              {damaged && damaged.files.count > 0 ? (
                <SnapraidFileList files={damaged.files} />
              ) : null}
              {onRepair && !syncFirst ? (
                <div>
                  <Button size="sm" variant="outline" onClick={onRepair}>
                    <Wrench aria-hidden="true" />
                    {intl.formatMessage(m("storage.pool.repairNow"))}
                  </Button>
                </div>
              ) : null}
            </>
          )}
        </section>
      ) : null}
      {repaired && !running ? <LastRepair repaired={repaired} /> : null}
    </>
  );
}

/** How a parity pool's last repair went, with the files it couldn't give back. */
function LastRepair({ repaired }: { repaired: Repaired }) {
  const intl = useIntl();
  const f = useFormat();
  const when = f.relative(new Date(repaired.finished));
  const lost = repaired.unrecoverable.count;
  let outcome: string;
  if (repaired.failed) {
    outcome = intl.formatMessage(m("storage.pool.repairedFailed"), {
      when,
      reason: repaired.failed,
    });
  } else if (repaired.stopped) {
    outcome = intl.formatMessage(m("storage.pool.repairedStopped"), { when });
  } else {
    outcome = intl.formatMessage(m("storage.pool.repairedSummary"), {
      when,
      files: repaired.recovered.count,
      blocks: repaired.fixed,
    });
  }
  return (
    <section className="flex flex-col gap-2 border-border border-t pt-3">
      <h3 className="font-medium text-sm">{intl.formatMessage(m("storage.pool.lastRepair"))}</h3>
      <p className="text-sm">
        {outcome}
        {repaired.left > 0 && !repaired.failed && !repaired.stopped
          ? ` ${intl.formatMessage(m("storage.pool.repairedLeft"), { count: repaired.left })}`
          : null}
      </p>
      {lost > 0 ? (
        <Alert
          tone="warning"
          title={intl.formatMessage(m("storage.pool.repairedLostTitle"), { count: lost })}
        >
          <div className="flex flex-col gap-2">
            <p>{intl.formatMessage(m("storage.pool.repairedLost"), { count: lost })}</p>
            <SnapraidFileList files={repaired.unrecoverable} suffix=".unrecoverable" />
          </div>
        </Alert>
      ) : null}
    </section>
  );
}

/** The pool's scrub, and a parity pool's parity. */
function ScrubCard({
  status,
  spec: { type, scrubOlderThanDays = 10 },
  onRepair,
}: {
  status: PoolStatus | undefined;
  spec: PoolSpec;
  /** Starts a repair of the damaged blocks, for whoever may. */
  onRepair?: () => void;
}) {
  const intl = useIntl();
  const f = useFormat();
  const scrub = status?.scrub;
  const parity = status?.parity;
  // A scrub of parity passes over whatever was written or checked lately,
  // which is everything while the pool is new.
  const passedOver = type === "parity" && !scrub?.errors && parity?.scrubbedPercent === 0;
  return (
    <Card>
      <CardHeader>
        <CardTitle>{intl.formatMessage(m("storage.pool.checks"))}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-3">
        {scrub?.running ? (
          <div className="flex flex-col gap-1">
            <p className="text-sm">{intl.formatMessage(m("storage.pool.scrubRunning"))}</p>
            <RunProgress
              label={intl.formatMessage(m("storage.pool.scrub"))}
              percent={runOf(parity, "scrub")?.percent ?? scrub.percent}
              minutesLeft={runOf(parity, "scrub")?.minutesLeft}
            />
          </div>
        ) : (
          <p className="text-sm">
            {scrub?.finished
              ? intl.formatMessage(
                  passedOver ? m("storage.pool.scrubNothing") : m("storage.pool.scrubFinished"),
                  {
                    when: f.relative(new Date(scrub.finished)),
                    errors: scrub.errors ?? 0,
                    days: scrubOlderThanDays,
                  },
                )
              : intl.formatMessage(m("storage.pool.scrubNever"))}
          </p>
        )}
        {type === "parity" && parity ? (
          <Facts label={intl.formatMessage(m("storage.pool.parity"))}>
            <Fact label={intl.formatMessage(m("storage.pool.paritySynced"))}>
              {intl.formatMessage(parity.synced ? m("storage.pool.yes") : m("storage.pool.no"))}
            </Fact>
            <Fact label={intl.formatMessage(m("storage.pool.paritySync"))}>
              {intl.formatMessage(m("storage.pool.runState"), { state: parity.sync })}
            </Fact>
            <Fact label={intl.formatMessage(m("storage.pool.parityScrubbed"))}>
              {f.percent(parity.scrubbedPercent / 100, 0)}
            </Fact>
            <Fact label={intl.formatMessage(m("storage.pool.parityOldest"))}>
              {parity.scrubbedPercent > 0
                ? intl.formatMessage(m("storage.pool.days"), { count: parity.oldestScrubDays })
                : intl.formatMessage(m("storage.pool.neverChecked"))}
            </Fact>
            <Fact label={intl.formatMessage(m("storage.pool.parityErrors"))}>
              {f.number(parity.errors)}
            </Fact>
          </Facts>
        ) : null}
        {type === "parity" && parity ? (
          <ParityDamage parity={parity} {...(onRepair ? { onRepair } : {})} />
        ) : null}
      </CardContent>
    </Card>
  );
}

/** Asks for the key a pool's encrypted disks open with, then previews keeping it. */
function KeyForm({ preview, busy }: { preview: (key: string) => void; busy: boolean }) {
  const intl = useIntl();
  const [key, setKey] = useState<Uint8Array | null>(null);
  const submit = (event: FormEvent) => {
    event.preventDefault();
    if (key) {
      preview(keySecret(key));
    }
  };
  return (
    <Form className="flex flex-col gap-4" onSubmit={submit}>
      <KeyFields onChange={setKey} />
      <DialogFooter>
        <Button type="submit" busy={busy}>
          {intl.formatMessage(m("storage.action.preview"))}
        </Button>
      </DialogFooter>
    </Form>
  );
}

/** One of the danger zone's actions: what it does, and its button. */
function DangerRow({
  title,
  help,
  children,
}: {
  title: string;
  help: string;
  children: ReactNode;
}) {
  return (
    <div className="flex flex-wrap items-center justify-between gap-3">
      <div className="flex max-w-xl flex-col gap-0.5">
        <p className="font-medium">{title}</p>
        <p className="text-muted-foreground text-sm">{help}</p>
      </div>
      {children}
    </div>
  );
}

function PoolDetail() {
  const intl = useIntl();
  const f = useFormat();
  const api = useApi();
  const navigate = useNavigate();
  const allowed = usePermission();
  const { poolId } = useParams({ strict: false }) as { poolId?: string };
  const one = useOne<PoolSpec, PoolStatus>(kindNames.pool, poolId);
  const pools = usePools();
  const disks = useDisks();
  const volumes = useVolumes();
  const inventory = useInventory();
  const change = useStorageChange();
  const pool = one.item;
  const kind = one.kind;
  if (!pool || !kind) {
    return (
      <Gate
        pending={one.pending}
        error={one.error}
        failed={intl.formatMessage(m("storage.pool.failed"))}
        onRetry={() => void one.refetch()}
      >
        {null}
      </Gate>
    );
  }
  const s = pool.status;
  const spec = pool.spec;
  const name = spec.name;
  const canAct = allowed("storage.pool.update");
  const free = freeDisks(inventory.data);
  const watched = new Map(disks.items.map((d) => [d.spec.serial, d]));
  const onPool = volumes.items.filter((v) => v.spec.pool === pool.id);
  const cache = spec.cache ? pools.items.find((p) => p.id === spec.cache?.pool) : undefined;
  const hasParity = (spec.disks ?? []).some((d) => d.role === "parity");
  const syncing = intl.formatMessage(
    s?.parityBuilt ? m("storage.pool.paritySyncing") : m("storage.pool.parityBuilding"),
  );
  const act =
    (action: string, input?: unknown): Sender =>
    (options) =>
      runAction(api, kind, pool.id, action, input, options);
  const simple = (action: string, title: string, description: string) =>
    change.launch({ title, description, send: act(action) });
  const devices: PoolDevice[] =
    s?.devices && s.devices.length > 0
      ? s.devices
      : (spec.disks ?? []).map((d) => ({
          serial: d.serial,
          role: d.role ?? "data",
          ...(d.slot ? { slot: d.slot } : {}),
          present: true,
          state: "pending" as const,
        }));
  // Disks that join a pool whose disks are encrypted are encrypted with its
  // key first.
  const encrypted = (spec.disks ?? []).some((d) => d.encrypted);
  const addDisk = () =>
    change.launch({
      title: intl.formatMessage(m("storage.pool.addTitle"), { pool: name }),
      description: intl.formatMessage(m("storage.pool.addHelp"), {
        encrypted: encrypted ? "yes" : "no",
      }),
      form: (preview, busy) => (
        <AddDiskForm
          pool={pool}
          disks={free}
          busy={busy}
          preview={preview}
          send={(serial, role) => act("add_disk", { serial, role, confirm: serial })}
        />
      ),
    });
  // Which disks can leave, and what that does, depends on the pool, as the
  // server plans it: a parity pool's data disks and a ZFS pool's disks are
  // only replaced, and a parity pool only gives up its highest parity level.
  const lastParity = (spec.disks ?? []).filter((d) => d.role === "parity").at(-1)?.serial;
  const dataDisks = (spec.disks ?? []).filter((d) => (d.role ?? "data") === "data").length;
  const takeOut = (d: PoolDevice): string | undefined => {
    switch (spec.type) {
      case "btrfs":
        return "btrfs";
      case "mdadm":
        // The array gives up only a disk it has: a spare, or one of a mirror
        // that keeps two disks without it.
        if (!d.present) {
          return undefined;
        }
        if (d.role === "spare") {
          return "spare";
        }
        return spec.layout === "raid1" && dataDisks > 2 ? "mirror" : undefined;
      case "parity":
        return d.role === "parity" && d.serial === lastParity ? "parity" : undefined;
      default:
        return undefined;
    }
  };
  const removeDisk = (serial: string, how: string) =>
    change.launch({
      title: intl.formatMessage(m("storage.pool.removeTitle"), { serial, pool: name }),
      description: intl.formatMessage(m("storage.pool.removeHelp"), { how }),
      send: act("remove_disk", { serial, confirm: name }),
      confirmText: name,
      // A Btrfs pool's removal runs as a job, which the dialog follows.
      keep: how === "btrfs",
    });
  const replaceDisk = (serial: string) =>
    change.launch({
      title: intl.formatMessage(m("storage.pool.replaceTitle"), { serial, pool: name }),
      description: intl.formatMessage(m("storage.pool.replaceHelp"), {
        encrypted: encrypted ? "yes" : "no",
      }),
      keep: true,
      form: (preview, busy) => (
        <ReplaceForm
          serial={serial}
          disks={free}
          busy={busy}
          preview={preview}
          send={(withSerial) =>
            act("replace_disk", { serial, with: withSerial, confirm: withSerial })
          }
        />
      ),
    });
  const balance = () =>
    change.launch({
      title: intl.formatMessage(m("storage.pool.balanceTitle"), { pool: name }),
      description: intl.formatMessage(m("storage.pool.balanceHelp")),
      form: (preview, busy) => (
        <BalanceForm
          pool={pool}
          busy={busy}
          preview={preview}
          send={(layout) => act("balance", { layout })}
        />
      ),
    });
  // A parity pool's repair runs as a job, which the dialog follows to what
  // it repaired and what it couldn't.
  const repair = () =>
    change.launch({
      title: intl.formatMessage(m("storage.pool.repairTitle"), { pool: name }),
      description: intl.formatMessage(m("storage.pool.repairHelp")),
      send: act("repair"),
      keep: true,
    });
  // Parity SnapRAID can't read, or that was written with failing memory, is
  // given up and worked out anew.
  const canBuildParity = canAct && !spec.readOnly && spec.type === "parity" && hasParity;
  const buildParity = () =>
    change.launch({
      title: intl.formatMessage(m("storage.pool.buildParityTitle"), { pool: name }),
      description: intl.formatMessage(m("storage.pool.buildParityHelp")),
      send: act("build_parity", { confirm: name }),
      confirmText: name,
    });
  const makeWritable = () =>
    change.launch({
      title: intl.formatMessage(m("storage.pool.writableTitle"), { pool: name }),
      description: intl.formatMessage(
        spec.type !== "parity"
          ? m("storage.pool.writableHelp")
          : hasParity
            ? m("storage.pool.writableParityHelp")
            : m("storage.pool.writableDisksHelp"),
      ),
      send: act("make_writable", { confirm: name }),
      confirmText: name,
    });
  // A pool taken in read-only whose key didn't open its disks takes it again.
  const giveKey = () =>
    change.launch({
      title: intl.formatMessage(m("storage.pool.keyTitle"), { pool: name }),
      description: intl.formatMessage(m("storage.pool.keyHelp")),
      form: (preview, busy) => (
        <KeyForm
          busy={busy}
          preview={(key) =>
            preview((options) =>
              updateResource(
                api,
                kind,
                pool.id,
                { spec, secrets: { encryptionKey: key }, revision: pool.resource.revision },
                options,
              ),
            )
          }
        />
      ),
    });
  const remove = () =>
    change.launch({
      title: intl.formatMessage(m("storage.pool.deleteTitle"), { pool: name }),
      description: intl.formatMessage(m("storage.pool.deleteHelp")),
      send: (options) => deleteResource(api, kind, pool.id, pool.resource.revision, options),
      confirmText: name,
      onApplied: () => void navigate({ to: `${base}/pools` }),
    });
  const usage = (s?.usage ?? []).map((u) => u.usedBytes);
  return (
    <div className="mx-auto flex max-w-6xl flex-col gap-6">
      <ScreenHeader
        back={{ to: `${base}/pools`, label: intl.formatMessage(m("storage.pools.title")) }}
        title={name}
        description={intl.formatMessage(m("storage.pool.mountedAt"), {
          path: s?.mount ?? `/mnt/racksail/${name}`,
        })}
        badges={
          <>
            <HealthDot health={s?.health} />
            <TypeBadge type={spec.type} />
            {spec.layout ? <Badge variant="outline">{layoutName(intl, spec.layout)}</Badge> : null}
            {spec.readOnly ? (
              <Badge variant="warning">{intl.formatMessage(m("storage.pool.readOnly"))}</Badge>
            ) : null}
          </>
        }
        actions={
          canAct && !spec.readOnly ? (
            <>
              <Button
                variant="outline"
                onClick={() =>
                  simple(
                    "scrub",
                    intl.formatMessage(m("storage.pool.scrubTitle"), { pool: name }),
                    intl.formatMessage(
                      spec.type === "parity"
                        ? m("storage.pool.scrubHelpParity")
                        : m("storage.pool.scrubHelp"),
                    ),
                  )
                }
              >
                <ScanSearch aria-hidden="true" />
                {intl.formatMessage(m("storage.pool.scrubNow"))}
              </Button>
              {spec.type === "parity" && hasParity ? (
                <Button
                  variant="outline"
                  onClick={() =>
                    simple(
                      "sync",
                      intl.formatMessage(m("storage.pool.syncTitle"), { pool: name }),
                      intl.formatMessage(m("storage.pool.syncHelp")),
                    )
                  }
                >
                  <RefreshCw aria-hidden="true" />
                  {intl.formatMessage(m("storage.pool.syncNow"))}
                </Button>
              ) : null}
              {spec.cache || (s?.draining?.length ?? 0) > 0 ? (
                <Button
                  variant="outline"
                  onClick={() =>
                    simple(
                      "run_mover",
                      intl.formatMessage(m("storage.pool.moverTitle"), { pool: name }),
                      intl.formatMessage(m("storage.pool.moverHelp")),
                    )
                  }
                >
                  <Truck aria-hidden="true" />
                  {intl.formatMessage(m("storage.pool.moverNow"))}
                </Button>
              ) : null}
              <Button asChild variant="outline">
                <Link to={`${base}/pools/${pool.id}/edit`}>
                  <Pencil aria-hidden="true" />
                  {intl.formatMessage(m("storage.pool.edit"))}
                </Link>
              </Button>
            </>
          ) : null
        }
      />
      {spec.readOnly ? (
        <Alert
          tone="warning"
          title={intl.formatMessage(m("storage.pool.readOnlyTitle"))}
          actions={
            canAct ? (
              <>
                {encrypted ? (
                  <Button size="sm" variant="outline" onClick={giveKey}>
                    <KeyRound aria-hidden="true" />
                    {intl.formatMessage(m("storage.pool.giveKey"))}
                  </Button>
                ) : null}
                <Button size="sm" variant="destructive" onClick={makeWritable}>
                  <LockOpen aria-hidden="true" />
                  {intl.formatMessage(m("storage.pool.makeWritable"))}
                </Button>
              </>
            ) : null
          }
        >
          {intl.formatMessage(
            spec.type === "parity" && hasParity
              ? m("storage.pool.readOnlyParityHelp")
              : m("storage.pool.readOnlyHelp"),
          )}
        </Alert>
      ) : null}
      {s?.phase === "failed" && s.message ? (
        <Alert tone="danger" title={intl.formatMessage(m("storage.pool.changeFailedTitle"))}>
          <p>{codedText(intl, s)}</p>
          <p className="mt-1">{intl.formatMessage(m("storage.pool.changeFailedHelp"))}</p>
        </Alert>
      ) : null}
      {s?.health === "failing" || s?.health === "degraded" ? (
        <Alert
          tone={s.health === "failing" ? "danger" : "warning"}
          title={intl.formatMessage(
            s.health === "failing"
              ? m("storage.pool.failingTitle")
              : m("storage.pool.degradedTitle"),
          )}
          actions={
            canBuildParity && s.problems?.includes("parity_unreadable") ? (
              <Button size="sm" variant="outline" onClick={buildParity}>
                <Hammer aria-hidden="true" />
                {intl.formatMessage(m("storage.pool.buildParity"))}
              </Button>
            ) : null
          }
        >
          <ProblemList problems={s.problems} of="pool" />
          {s.problems?.some((p) => lostDisks.has(p)) ? (
            <p className="mt-1">{intl.formatMessage(m("storage.pool.degradedHelp"))}</p>
          ) : null}
        </Alert>
      ) : null}
      {s?.rebuild ? (
        <Alert
          tone="info"
          title={intl.formatMessage(m("storage.pool.rebuilding"), { action: s.rebuild.action })}
        >
          <RunProgress
            label={intl.formatMessage(m("storage.pool.rebuilding"), { action: s.rebuild.action })}
            percent={runOf(s.parity, "fix")?.percent ?? s.rebuild.percent}
            minutesLeft={runOf(s.parity, "fix")?.minutesLeft}
            after={intl.formatMessage(m("storage.pool.rebuildingHelp"))}
          />
        </Alert>
      ) : null}
      {s?.parity?.sync === "running" ? (
        <Alert tone="info" title={syncing}>
          <RunProgress
            label={syncing}
            percent={runOf(s.parity, "sync")?.percent}
            minutesLeft={runOf(s.parity, "sync")?.minutesLeft}
            after={intl.formatMessage(m("storage.pool.rebuildingHelp"))}
          />
        </Alert>
      ) : null}
      <div className="grid gap-4 lg:grid-cols-2">
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("storage.pool.space"))}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            {s?.sizeBytes ? (
              <UsageBar used={s.usedBytes ?? 0} size={s.sizeBytes} />
            ) : (
              <p className="text-muted-foreground text-sm">
                {intl.formatMessage(m("storage.pool.noSize"))}
              </p>
            )}
            <RedundancyLine pool={pool} />
            <ForecastLine pool={pool} />
            {usage.length > 1 ? (
              <Sparkline values={usage} label={intl.formatMessage(m("storage.pool.usageChart"))} />
            ) : null}
            {s?.forecast && s.forecast.samples >= 2 ? (
              <p className="text-muted-foreground text-xs">
                {intl.formatMessage(m("storage.pool.growth"), {
                  rate: f.bytes(Math.abs(s.forecast.growthBytesPerDay)),
                  direction: s.forecast.growthBytesPerDay < 0 ? "down" : "up",
                })}
              </p>
            ) : null}
          </CardContent>
        </Card>
        <ScrubCard
          status={s}
          spec={spec}
          {...(canAct && !spec.readOnly && hasParity ? { onRepair: repair } : {})}
        />
      </div>
      <Section
        title={intl.formatMessage(m("storage.pool.disks"))}
        actions={
          canAct && !spec.readOnly ? (
            <>
              {spec.type === "btrfs" ? (
                <Button variant="outline" onClick={balance}>
                  <Layers aria-hidden="true" />
                  {intl.formatMessage(m("storage.pool.balance"))}
                </Button>
              ) : null}
              <Button variant="outline" onClick={addDisk} disabled={free.length === 0}>
                <Plus aria-hidden="true" />
                {intl.formatMessage(m("storage.pool.addDisk"))}
              </Button>
            </>
          ) : null
        }
      >
        <Table aria-label={intl.formatMessage(m("storage.pool.disks"))}>
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m("storage.pool.col.disk"))}</TableHead>
              <TableHead>{intl.formatMessage(m("storage.pool.col.role"))}</TableHead>
              <TableHead>{intl.formatMessage(m("storage.pool.col.state"))}</TableHead>
              <TableHead>{intl.formatMessage(m("storage.pool.col.size"))}</TableHead>
              <TableHead>
                <span className="sr-only">{intl.formatMessage(m("storage.pool.col.actions"))}</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {devices.map((d) => {
              const disk = watched.get(d.serial);
              return (
                <TableRow key={`${d.serial}-${d.slot ?? ""}`}>
                  <TableCell>
                    <span className="flex flex-col">
                      {disk ? (
                        <Link
                          to={`${base}/disks/${disk.id}`}
                          className="font-medium hover:underline focus-visible:focus-ring"
                        >
                          {disk.spec.label || d.serial}
                        </Link>
                      ) : (
                        <span className="font-medium">{d.serial}</span>
                      )}
                      <span className="font-mono text-muted-foreground text-xs">
                        {joinDetails(intl, [
                          d.slot,
                          d.device ? (
                            <span key="device" translate="no">
                              {d.device}
                            </span>
                          ) : null,
                        ])}
                      </span>
                    </span>
                  </TableCell>
                  <TableCell>
                    {intl.formatMessage(
                      d.role === "parity"
                        ? m("storage.role.parity")
                        : d.role === "spare"
                          ? m("storage.role.spare")
                          : m("storage.role.data"),
                    )}
                  </TableCell>
                  <TableCell>
                    <Badge variant={stateVariant[d.state]}>
                      {intl.formatMessage(stateMessages[d.state])}
                    </Badge>
                  </TableCell>
                  <TableCell className="tabular-nums">
                    {d.sizeBytes ? f.bytes(d.sizeBytes) : ""}
                    {d.usedBytes && d.sizeBytes ? (
                      <span className="block text-muted-foreground text-xs">
                        {intl.formatMessage(m("storage.pool.diskUsed"), {
                          used: f.bytes(d.usedBytes),
                        })}
                      </span>
                    ) : null}
                  </TableCell>
                  <TableCell className="text-end">
                    {canAct && !spec.readOnly ? (
                      <span className="inline-flex gap-2">
                        <Button
                          size="sm"
                          variant="outline"
                          onClick={() => replaceDisk(d.serial)}
                          disabled={free.length === 0}
                        >
                          <ArrowLeftRight aria-hidden="true" />
                          {intl.formatMessage(m("storage.pool.replace"))}
                        </Button>
                        {takeOut(d) ? (
                          <Button
                            size="sm"
                            variant="ghost"
                            onClick={() => removeDisk(d.serial, takeOut(d) ?? "")}
                          >
                            {intl.formatMessage(m("storage.pool.remove"))}
                          </Button>
                        ) : null}
                      </span>
                    ) : null}
                  </TableCell>
                </TableRow>
              );
            })}
          </TableBody>
        </Table>
      </Section>
      {spec.type === "parity" ? (
        <Section
          title={intl.formatMessage(m("storage.cache.title"))}
          description={intl.formatMessage(m("storage.cache.short"))}
          actions={
            <Button asChild variant="outline">
              <Link to={`${base}/cache`}>{intl.formatMessage(m("storage.cache.manage"))}</Link>
            </Button>
          }
        >
          <p className="text-sm">
            {spec.cache
              ? intl.formatMessage(m("storage.cache.on"), {
                  cache: cache?.spec.name ?? spec.cache.pool,
                  mover: intl.formatMessage(m("storage.pool.runState"), {
                    state: s?.mover ?? "idle",
                  }),
                })
              : intl.formatMessage(m("storage.cache.off"))}
          </p>
          {s?.unread?.length ? (
            <Alert tone="warning" className="mt-3">
              {intl.formatMessage(m("storage.problem.cache_unreadable"))}
            </Alert>
          ) : s?.draining?.length ? (
            <Alert tone="info" className="mt-3">
              {intl.formatMessage(m("storage.cache.draining"))}
            </Alert>
          ) : null}
        </Section>
      ) : null}
      <Section title={intl.formatMessage(m("storage.pool.volumes"))}>
        {onPool.length === 0 ? (
          <EmptyState icon={FolderOpen} title={intl.formatMessage(m("storage.pool.noVolumes"))} />
        ) : (
          <ul className="flex flex-col gap-2">
            {onPool.map((v) => (
              <li
                key={v.id}
                className="flex flex-wrap items-center justify-between gap-2 rounded-md border border-border p-3"
              >
                <span className="flex min-w-0 flex-col">
                  <span className="flex flex-wrap items-center gap-2">
                    <Link
                      to={`${base}/volumes/${v.id}`}
                      className="font-medium hover:underline focus-visible:focus-ring"
                    >
                      {v.spec.name}
                    </Link>
                    <Badge variant="outline">
                      {intl.formatMessage(purposeMessages[v.spec.purpose])}
                    </Badge>
                  </span>
                  <span className="break-all font-mono text-muted-foreground text-xs">
                    {v.status?.path ?? ""}
                  </span>
                </span>
                <span className="text-muted-foreground text-sm">
                  <VolumeSpace volume={v} />
                </span>
              </li>
            ))}
          </ul>
        )}
      </Section>
      <PoolFolders pool={pool} volumes={volumes.items} />
      {canBuildParity || allowed("storage.pool.delete") ? (
        <Section
          title={intl.formatMessage(m("storage.danger.title"))}
          className="critical-area rounded-lg border p-4"
        >
          {canBuildParity ? (
            <DangerRow
              title={intl.formatMessage(m("storage.pool.buildParity"))}
              help={intl.formatMessage(m("storage.pool.buildParityWhen"))}
            >
              <Button variant="critical" onClick={buildParity}>
                <Hammer aria-hidden="true" />
                {intl.formatMessage(m("storage.pool.buildParity"))}
              </Button>
            </DangerRow>
          ) : null}
          {allowed("storage.pool.delete") ? (
            <DangerRow
              title={intl.formatMessage(m("storage.pool.delete"))}
              help={intl.formatMessage(
                onPool.length > 0
                  ? m("storage.pool.deleteHasVolumes")
                  : m("storage.pool.deleteHelp"),
                { count: onPool.length },
              )}
            >
              <Button variant="critical" onClick={remove} disabled={onPool.length > 0}>
                <Trash2 aria-hidden="true" />
                {intl.formatMessage(m("storage.pool.delete"))}
              </Button>
            </DangerRow>
          ) : null}
        </Section>
      ) : null}
      {change.dialog}
    </div>
  );
}

export default function PoolScreen() {
  return (
    <StorageScreen>
      <PoolDetail />
    </StorageScreen>
  );
}
