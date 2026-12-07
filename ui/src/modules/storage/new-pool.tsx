import { Link, useNavigate } from "@tanstack/react-router";
import { HardDrive } from "lucide-react";
import { useId, useState } from "react";
import { useIntl } from "react-intl";
import { createResource } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Checkbox, RadioGroup, RadioGroupItem } from "@/design/components/ui/choice";
import { Alert, Badge } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Input } from "@/design/components/ui/input";
import { EmptyState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import { useStorageChange } from "./change";
import {
  freeDisks,
  type InventoryDisk,
  layouts,
  type PoolSpec,
  type PoolType,
  redundancy,
  usableBytes,
  useInventory,
  usePools,
  useZFS,
} from "./data";
import { DiskKind } from "./disks";
import { m } from "./ids";
import {
  base,
  Gate,
  layoutHelp,
  layoutMessages,
  ScreenHeader,
  StorageScreen,
  typeHelp,
  typeMessages,
} from "./parts";

type Role = "data" | "parity" | "spare";

const types: PoolType[] = ["btrfs", "mdadm", "zfs", "parity"];

/** The words a pool's name may be made of, as the server checks them. */
export const poolNamePattern = /^[a-z][a-z0-9_]{0,31}$/;

const fileSystems: Record<PoolType, string[]> = {
  btrfs: [],
  mdadm: ["xfs", "ext4"],
  zfs: [],
  parity: ["xfs", "ext4", "btrfs"],
};

const compressions: Record<PoolType, string[]> = {
  btrfs: ["zstd", "lzo", "none"],
  mdadm: [],
  zfs: ["lz4", "zstd", "none"],
  parity: [],
};

/** The layout a pool of so many data disks starts with. */
function defaultLayout(type: PoolType, data: number): string {
  switch (type) {
    case "btrfs":
      return data >= 2 ? "raid1" : "single";
    case "mdadm":
      return data >= 4 ? "raid6" : data === 3 ? "raid5" : "raid1";
    case "zfs":
      return data >= 4 ? "raidz2" : data === 3 ? "raidz1" : data === 2 ? "mirror" : "single";
    case "parity":
      return "";
  }
}

function NewPool() {
  const intl = useIntl();
  const f = useFormat();
  const api = useApi();
  const navigate = useNavigate();
  const id = useId();
  const inventory = useInventory();
  const pools = usePools();
  const zfs = useZFS();
  const change = useStorageChange();
  const [type, setType] = useState<PoolType | null>(null);
  const [roles, setRoles] = useState<Record<string, Role>>({});
  const [layout, setLayout] = useState<string | null>(null);
  const [name, setName] = useState("");
  const [fileSystem, setFileSystem] = useState("xfs");
  const [compression, setCompression] = useState<string | null>(null);
  const [isDefault, setDefault] = useState(false);
  const [touched, setTouched] = useState(false);

  const free = freeDisks(inventory.data);
  const chosen = free.filter((d) => d.serial && roles[d.serial]);
  const roleOf = (d: InventoryDisk): Role => roles[d.serial ?? ""] ?? "data";
  const data = chosen.filter((d) => roleOf(d) === "data");
  const parity = chosen.filter((d) => roleOf(d) === "parity");
  const shownLayout = type ? (layout ?? defaultLayout(type, data.length)) : "";
  const usable = type
    ? usableBytes(
        type,
        shownLayout,
        data.map((d) => d.sizeBytes),
      )
    : 0;
  const keeps = type ? redundancy(type, shownLayout, data.length, parity.length) : 0;
  const nameTaken = pools.items.some((p) => p.spec.name === name);
  const nameError =
    touched && !poolNamePattern.test(name)
      ? intl.formatMessage(m("storage.newPool.nameInvalid"))
      : nameTaken
        ? intl.formatMessage(m("storage.newPool.nameTaken"))
        : undefined;
  const fewest = type
    ? ((layouts[type] as Record<string, number | undefined>)[shownLayout] ?? 1)
    : 1;
  const largestData = Math.max(0, ...data.map((d) => d.sizeBytes));
  const smallParity = parity.some((d) => d.sizeBytes < largestData);
  const mixed =
    (type === "mdadm" || type === "zfs") &&
    new Set(data.map((d) => Math.round(d.sizeBytes / 1e10))).size > 1;
  const zfsBlocked = type === "zfs" && zfs.data !== undefined && !zfs.data.allowed;
  const ready =
    type !== null &&
    data.length >= fewest &&
    poolNamePattern.test(name) &&
    !nameTaken &&
    !smallParity &&
    !zfsBlocked;

  const pick = (next: PoolType) => {
    setType(next);
    setLayout(null);
    setCompression(null);
    setFileSystem("xfs");
    setRoles((current) =>
      Object.fromEntries(
        Object.entries(current).map(([serial, role]) => [
          serial,
          (role === "parity" && next !== "parity") || (role === "spare" && next !== "mdadm")
            ? "data"
            : role,
        ]),
      ),
    );
  };
  const toggle = (serial: string, on: boolean) =>
    setRoles((current) => {
      const next = { ...current };
      if (on) {
        next[serial] = "data";
      } else {
        delete next[serial];
      }
      return next;
    });

  const submit = () => {
    setTouched(true);
    const kind = pools.kind;
    if (!ready || !kind || !type) {
      return;
    }
    const spec: PoolSpec = {
      name,
      type,
      disks: chosen.map((d) => ({ serial: d.serial ?? "", role: roleOf(d) })),
      ...(type !== "parity" && shownLayout ? { layout: shownLayout as PoolSpec["layout"] } : {}),
      ...(fileSystems[type].length > 0 ? { fileSystem: fileSystem as PoolSpec["fileSystem"] } : {}),
      ...(compressions[type].length > 0
        ? { compression: (compression ?? compressions[type][0]) as PoolSpec["compression"] }
        : {}),
      ...(isDefault ? { default: true } : {}),
    };
    change.launch({
      title: intl.formatMessage(m("storage.newPool.changeTitle"), { name }),
      description: intl.formatMessage(m("storage.newPool.changeHelp"), { count: chosen.length }),
      // Making a pool formats its disks: the name typed in the preview is
      // the confirmation the server asks for too.
      send: (options) =>
        createResource(api, kind, { spec, scope: { level: "server" }, confirm: name }, options),
      confirmText: name,
      onApplied: (applied) => {
        const created = applied.changes?.[0]?.id;
        void navigate({ to: created ? `${base}/pools/${created}` : `${base}/pools` });
      },
    });
  };

  return (
    <Gate
      pending={inventory.isPending || pools.pending}
      error={inventory.error ?? pools.error}
      failed={intl.formatMessage(m("storage.newPool.failed"))}
      onRetry={() => void inventory.refetch()}
    >
      <div className="mx-auto flex max-w-4xl flex-col gap-6">
        <ScreenHeader
          back={{ to: `${base}/pools`, label: intl.formatMessage(m("storage.pools.title")) }}
          title={intl.formatMessage(m("storage.newPool.title"))}
          description={intl.formatMessage(m("storage.newPool.description"))}
        />
        <Card>
          <CardHeader>
            <CardTitle id={`${id}-type`}>
              {intl.formatMessage(m("storage.newPool.typeStep"))}
            </CardTitle>
          </CardHeader>
          <CardContent>
            <RadioGroup
              aria-labelledby={`${id}-type`}
              value={type ?? ""}
              onValueChange={(v) => pick(v as PoolType)}
              className="grid gap-3 md:grid-cols-2"
            >
              {types.map((t) => (
                <div
                  key={t}
                  className="flex items-start gap-3 rounded-lg border border-border p-3 has-[[data-state=checked]]:border-primary"
                >
                  <RadioGroupItem id={`${id}-type-${t}`} value={t} className="mt-1" />
                  <Label htmlFor={`${id}-type-${t}`} className="flex flex-col items-start gap-1">
                    <span className="font-semibold">{intl.formatMessage(typeMessages[t])}</span>
                    <span className="font-normal text-muted-foreground text-sm">
                      {intl.formatMessage(typeHelp[t])}
                    </span>
                  </Label>
                </div>
              ))}
            </RadioGroup>
            {zfsBlocked ? (
              <Alert
                tone="warning"
                className="mt-4"
                title={intl.formatMessage(m("storage.newPool.zfsNotAllowed"))}
                actions={
                  <Button asChild size="sm" variant="outline">
                    <Link to="/settings/storage/disks">
                      {intl.formatMessage(m("storage.newPool.zfsSettings"))}
                    </Link>
                  </Button>
                }
              >
                {intl.formatMessage(m("storage.newPool.zfsNotAllowedHelp"))}
              </Alert>
            ) : null}
          </CardContent>
        </Card>
        {type ? (
          <>
            <Card>
              <CardHeader>
                <CardTitle>{intl.formatMessage(m("storage.newPool.disksStep"))}</CardTitle>
                <p className="text-muted-foreground text-sm">
                  {intl.formatMessage(
                    type === "parity"
                      ? m("storage.newPool.disksParityHelp")
                      : type === "mdadm"
                        ? m("storage.newPool.disksArrayHelp")
                        : m("storage.newPool.disksHelp"),
                  )}
                </p>
              </CardHeader>
              <CardContent>
                {free.length === 0 ? (
                  <EmptyState
                    icon={HardDrive}
                    title={intl.formatMessage(m("storage.newPool.noDisks"))}
                    description={intl.formatMessage(m("storage.newPool.noDisksHelp"))}
                  />
                ) : (
                  <ul className="flex flex-col gap-2">
                    {free.map((d) => {
                      const serial = d.serial ?? "";
                      const on = Boolean(roles[serial]);
                      const check = `${id}-disk-${serial}`;
                      return (
                        <li
                          key={serial}
                          className="flex flex-wrap items-center gap-3 rounded-lg border border-border p-3"
                        >
                          <Checkbox
                            id={check}
                            checked={on}
                            onCheckedChange={(v) => toggle(serial, v === true)}
                          />
                          <Label
                            htmlFor={check}
                            className="flex min-w-0 flex-1 flex-col items-start gap-0.5"
                          >
                            <span className="flex flex-wrap items-center gap-2">
                              <span className="font-medium">{d.model ?? d.name}</span>
                              <DiskKind disk={d} />
                              {d.blank ? null : (
                                <Badge variant="warning">
                                  {intl.formatMessage(m("storage.newPool.holdsData"))}
                                </Badge>
                              )}
                            </span>
                            <span className="font-normal text-muted-foreground text-xs">
                              {intl.formatMessage(m("storage.newPool.diskLine"), {
                                size: f.bytes(d.sizeBytes),
                                serial,
                                name: d.name,
                              })}
                            </span>
                          </Label>
                          {on && (type === "parity" || type === "mdadm") ? (
                            <RadioGroup
                              aria-label={intl.formatMessage(m("storage.newPool.role"), { serial })}
                              value={roleOf(d)}
                              onValueChange={(v) =>
                                setRoles((current) => ({ ...current, [serial]: v as Role }))
                              }
                              className="flex gap-4"
                            >
                              {(type === "parity" ? ["data", "parity"] : ["data", "spare"]).map(
                                (r) => (
                                  <div key={r} className="flex items-center gap-2">
                                    <RadioGroupItem id={`${check}-${r}`} value={r} />
                                    <Label htmlFor={`${check}-${r}`}>
                                      {intl.formatMessage(
                                        r === "parity"
                                          ? m("storage.role.parity")
                                          : r === "spare"
                                            ? m("storage.role.spare")
                                            : m("storage.role.data"),
                                      )}
                                    </Label>
                                  </div>
                                ),
                              )}
                            </RadioGroup>
                          ) : null}
                        </li>
                      );
                    })}
                  </ul>
                )}
              </CardContent>
            </Card>
            {type !== "parity" ? (
              <Card>
                <CardHeader>
                  <CardTitle id={`${id}-layout`}>
                    {intl.formatMessage(m("storage.newPool.layoutStep"))}
                  </CardTitle>
                </CardHeader>
                <CardContent>
                  <RadioGroup
                    aria-labelledby={`${id}-layout`}
                    value={shownLayout}
                    onValueChange={setLayout}
                    className="flex flex-col gap-3"
                  >
                    {Object.entries(layouts[type]).map(([l, min]) => {
                      const enough = data.length >= (min ?? 1);
                      return (
                        <div key={l} className="flex items-start gap-3">
                          <RadioGroupItem
                            id={`${id}-layout-${l}`}
                            value={l}
                            disabled={!enough}
                            className="mt-0.5"
                          />
                          <Label
                            htmlFor={`${id}-layout-${l}`}
                            className="flex flex-col items-start gap-0.5"
                          >
                            <span>
                              {intl.formatMessage(layoutMessages[l] ?? m("storage.layout.single"))}
                            </span>
                            <span className="font-normal text-muted-foreground text-xs">
                              {intl.formatMessage(layoutHelp[l] ?? m("storage.layout.single.help"))}{" "}
                              {enough
                                ? null
                                : intl.formatMessage(m("storage.newPool.needsDisks"), {
                                    count: min ?? 1,
                                  })}
                            </span>
                          </Label>
                        </div>
                      );
                    })}
                  </RadioGroup>
                </CardContent>
              </Card>
            ) : null}
            <Card>
              <CardHeader>
                <CardTitle>{intl.formatMessage(m("storage.newPool.nameStep"))}</CardTitle>
              </CardHeader>
              <CardContent className="flex flex-col gap-4">
                <Field
                  label={intl.formatMessage(m("storage.newPool.name"))}
                  description={intl.formatMessage(m("storage.newPool.nameHelp"), {
                    path: `/mnt/racksail/${name || "…"}`,
                  })}
                  error={nameError}
                >
                  <Input
                    value={name}
                    autoComplete="off"
                    spellCheck={false}
                    onChange={(e) => setName(e.target.value.toLowerCase())}
                    onBlur={() => setTouched(true)}
                  />
                </Field>
                {fileSystems[type].length > 0 ? (
                  <div className="flex flex-col gap-2">
                    <p id={`${id}-fs`} className="font-medium text-sm">
                      {intl.formatMessage(m("storage.newPool.fileSystem"))}
                    </p>
                    <RadioGroup
                      aria-labelledby={`${id}-fs`}
                      value={fileSystem}
                      onValueChange={setFileSystem}
                      className="flex flex-wrap gap-4"
                    >
                      {fileSystems[type].map((fs) => (
                        <div key={fs} className="flex items-center gap-2">
                          <RadioGroupItem id={`${id}-fs-${fs}`} value={fs} />
                          <Label htmlFor={`${id}-fs-${fs}`}>
                            {intl.formatMessage(
                              fs === "ext4"
                                ? m("storage.fs.ext4")
                                : fs === "btrfs"
                                  ? m("storage.fs.btrfs")
                                  : m("storage.fs.xfs"),
                            )}
                          </Label>
                        </div>
                      ))}
                    </RadioGroup>
                  </div>
                ) : null}
                {compressions[type].length > 0 ? (
                  <div className="flex flex-col gap-2">
                    <p id={`${id}-compression`} className="font-medium text-sm">
                      {intl.formatMessage(m("storage.newPool.compression"))}
                    </p>
                    <RadioGroup
                      aria-labelledby={`${id}-compression`}
                      value={compression ?? compressions[type][0] ?? ""}
                      onValueChange={setCompression}
                      className="flex flex-wrap gap-4"
                    >
                      {compressions[type].map((c) => (
                        <div key={c} className="flex items-center gap-2">
                          <RadioGroupItem id={`${id}-compression-${c}`} value={c} />
                          <Label htmlFor={`${id}-compression-${c}`}>
                            {intl.formatMessage(
                              c === "none"
                                ? m("storage.compression.none")
                                : c === "lzo"
                                  ? m("storage.compression.lzo")
                                  : c === "lz4"
                                    ? m("storage.compression.lz4")
                                    : m("storage.compression.zstd"),
                            )}
                          </Label>
                        </div>
                      ))}
                    </RadioGroup>
                  </div>
                ) : null}
                <div className="flex items-start gap-3">
                  <Checkbox
                    id={`${id}-default`}
                    checked={isDefault}
                    onCheckedChange={(v) => setDefault(v === true)}
                  />
                  <Label htmlFor={`${id}-default`} className="flex flex-col items-start gap-0.5">
                    <span>{intl.formatMessage(m("storage.newPool.default"))}</span>
                    <span className="font-normal text-muted-foreground text-xs">
                      {intl.formatMessage(m("storage.newPool.defaultHelp"))}
                    </span>
                  </Label>
                </div>
              </CardContent>
            </Card>
            <Card>
              <CardHeader>
                <CardTitle>{intl.formatMessage(m("storage.newPool.summary"))}</CardTitle>
              </CardHeader>
              <CardContent className="flex flex-col gap-3">
                <p>
                  {intl.formatMessage(m("storage.newPool.summaryLine"), {
                    count: chosen.length,
                    usable: f.bytes(usable),
                  })}
                </p>
                <p className="text-muted-foreground text-sm">
                  {intl.formatMessage(
                    type === "parity"
                      ? m("storage.pool.parityRedundancy")
                      : m("storage.pool.redundancy"),
                    { count: keeps },
                  )}
                </p>
                {data.length < fewest ? (
                  <Alert tone="info">
                    {intl.formatMessage(m("storage.newPool.needsDisks"), { count: fewest })}
                  </Alert>
                ) : null}
                {smallParity ? (
                  <Alert tone="danger">
                    {intl.formatMessage(m("storage.newPool.parityTooSmall"))}
                  </Alert>
                ) : null}
                {mixed ? (
                  <Alert tone="warning">
                    {intl.formatMessage(m("storage.newPool.mixedSizes"))}
                  </Alert>
                ) : null}
                {type === "parity" && parity.length === 0 && data.length > 0 ? (
                  <Alert tone="warning">{intl.formatMessage(m("storage.newPool.noParity"))}</Alert>
                ) : null}
                {chosen.length > 0 ? (
                  <Alert tone="danger" title={intl.formatMessage(m("storage.newPool.erases"))}>
                    {intl.formatMessage(m("storage.newPool.erasesHelp"), {
                      disks: intl.formatList(chosen.map((d) => d.serial ?? d.name)),
                    })}
                  </Alert>
                ) : null}
                <div className="flex justify-end">
                  <Button onClick={submit} disabled={!ready && touched}>
                    {intl.formatMessage(m("storage.action.preview"))}
                  </Button>
                </div>
              </CardContent>
            </Card>
          </>
        ) : null}
      </div>
      {change.dialog}
    </Gate>
  );
}

export default function NewPoolScreen() {
  return (
    <StorageScreen>
      <NewPool />
    </StorageScreen>
  );
}
