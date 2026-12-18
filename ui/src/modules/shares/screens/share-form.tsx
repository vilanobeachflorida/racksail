import { Link, useNavigate, useParams, useSearch } from "@tanstack/react-router";
import { ArrowLeft, FolderTree, Plus, Trash2 } from "lucide-react";
import { type ReactNode, useState } from "react";
import { useIntl } from "react-intl";
import { createResource, updateResource } from "@/app/screens/resources/api";
import { newResourceID } from "@/app/screens/resources/ids";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Checkbox, RadioGroup, RadioGroupItem, Switch } from "@/design/components/ui/choice";
import { Alert } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Input } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import {
  type NFSClient,
  ownerScope,
  paths,
  type Share,
  type ShareSpec,
  sameScope,
  useOwners,
  usePools,
  useShare,
  useShareGroups,
  useShareKinds,
  useShareUsers,
} from "../api";
import { asGigabytes, gigabytes, m, OwnerField, useChange, withScreenMessages } from "../parts";

const namePattern = /^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$/;
const reserved = ["global", "homes", "printers"];

type Access = "read" | "write";
type Guest = "off" | "read" | "write";
type Schedule = "hourly" | "daily" | "weekly";
type Squash = "all" | "root" | "none";

/** One row of who may use a share: a share user's or group's ID. */
interface Member {
  /** Tells the row apart while people add and remove rows. */
  key: string;
  who: string;
  access: Access;
}

/** One NFS client, as people edit it. */
interface Client {
  key: string;
  network: string;
  readOnly: boolean;
  squash: Squash;
}

const rowKey = () => crypto.randomUUID();

/** What the form holds, as people edit it. */
interface FormState {
  owner: string;
  name: string;
  description: string;
  pool: string;
  quota: string;
  smb: boolean;
  nfs: boolean;
  webdav: boolean;
  members: Member[];
  guest: Guest;
  readOnly: boolean;
  hidden: boolean;
  timeMachine: boolean;
  timeMachineMax: string;
  recycle: boolean;
  keepDays: string;
  snapshots: boolean;
  schedule: Schedule;
  keep: string;
  clients: Client[];
  /**
   * Whether the server's apps may use the files too, which is settled when
   * the share is made, as a migration does, so the form only passes it on.
   */
  openFiles: boolean;
  /**
   * The folder of the pool the share is made of where it is, as a pool's
   * page offers, which is settled when the share is made too.
   */
  existing: string;
}

const blank: FormState = {
  owner: "",
  name: "",
  description: "",
  pool: "",
  quota: "",
  smb: true,
  nfs: false,
  webdav: false,
  members: [],
  guest: "off",
  readOnly: false,
  hidden: false,
  timeMachine: false,
  timeMachineMax: "",
  recycle: true,
  keepDays: "30",
  snapshots: false,
  schedule: "daily",
  keep: "14",
  clients: [],
  openFiles: false,
  existing: "",
};

/** What a pool's page asks of a new share of one of its folders. */
interface FolderSearch {
  pool?: unknown;
  existing?: unknown;
  name?: unknown;
}

/**
 * A new share of a folder where it is, as a pool's page opens the form:
 * the folder's pool, the folder, and a name made of the folder's. Its
 * files keep their owners, so they stay open to the server's apps.
 */
function fromFolder(search: FolderSearch): FormState | undefined {
  const { pool, existing, name } = search;
  if (typeof pool !== "string" || typeof existing !== "string" || !pool || !existing) {
    return undefined;
  }
  return {
    ...blank,
    pool,
    existing,
    // The router reads a name of digits alone, such as 2024, as a number.
    name: typeof name === "string" || typeof name === "number" ? String(name) : "",
    openFiles: true,
  };
}

/** The form's state of a share there is. */
function fromShare(share: Share): FormState {
  const s = share.spec;
  return {
    owner: share.scope?.level === "account" ? (share.scope.id ?? "") : "",
    name: s.name,
    description: s.description ?? "",
    pool: s.pool ?? "",
    quota: asGigabytes(s.quotaBytes),
    smb: Boolean(s.protocols?.smb),
    nfs: Boolean(s.protocols?.nfs),
    webdav: Boolean(s.protocols?.webdav),
    members: (s.access ?? []).map((g) => ({
      key: rowKey(),
      who: g.user || g.group || "",
      access: g.access === "write" ? "write" : "read",
    })),
    guest: (s.guest as Guest | undefined) ?? "off",
    readOnly: Boolean(s.readOnly),
    hidden: Boolean(s.hidden),
    timeMachine: Boolean(s.timeMachine?.enabled),
    timeMachineMax: asGigabytes(s.timeMachine?.maxBytes),
    recycle: Boolean(s.recycleBin?.enabled),
    keepDays: String(s.recycleBin?.keepDays ?? 0),
    snapshots: Boolean(s.snapshots?.enabled),
    schedule: (s.snapshots?.schedule as Schedule | undefined) || "daily",
    keep: String(s.snapshots?.keep || 14),
    clients: (s.nfs?.clients ?? []).map((c: NFSClient) => ({
      key: rowKey(),
      network: c.network,
      readOnly: Boolean(c.readOnly),
      squash: (c.squash as Squash | undefined) || "all",
    })),
    openFiles: Boolean(s.openFiles),
    existing: s.existing ?? "",
  };
}

/** The share's settings the form makes. */
function toSpec(f: FormState): ShareSpec {
  const whole = (text: string, fallback: number) => {
    const n = Number.parseInt(text, 10);
    return Number.isFinite(n) && n >= 0 ? n : fallback;
  };
  const quota = gigabytes(f.quota);
  const tmMax = gigabytes(f.timeMachineMax);
  return {
    name: f.name.trim(),
    ...(f.description.trim() ? { description: f.description.trim() } : {}),
    ...(f.pool ? { pool: f.pool } : {}),
    ...(quota ? { quotaBytes: quota } : {}),
    protocols: { smb: f.smb, nfs: f.nfs, webdav: f.webdav },
    readOnly: f.readOnly,
    hidden: f.hidden,
    // Guests come in over SMB or WebDAV, and the recycle bin keeps what
    // SMB deletes, so neither outlives the protocols it needs.
    guest: f.smb || f.webdav ? f.guest : "off",
    access: f.members
      .filter((r) => r.who)
      .map((r) =>
        r.who.startsWith("shgroup_")
          ? { group: r.who, access: r.access }
          : { user: r.who, access: r.access },
      ),
    timeMachine: { enabled: f.timeMachine, ...(f.timeMachine && tmMax ? { maxBytes: tmMax } : {}) },
    recycleBin:
      f.recycle && f.smb
        ? { enabled: true, keepDays: whole(f.keepDays, 30) }
        : { enabled: false, keepDays: 0 },
    snapshots: f.snapshots
      ? { enabled: true, schedule: f.schedule, keep: whole(f.keep, 14) }
      : { enabled: false },
    nfs: {
      clients: f.nfs
        ? f.clients
            .filter((c) => c.network.trim())
            .map((c) => ({
              network: c.network.trim(),
              ...(c.readOnly ? { readOnly: true } : {}),
              squash: c.squash,
            }))
        : [],
    },
    ...(f.openFiles || f.existing ? { openFiles: true } : {}),
    ...(f.existing ? { existing: f.existing } : {}),
  } as ShareSpec;
}

/**
 * Why a share can't take snapshots, as the server would refuse them: it is
 * a folder shared where it is, its pool keeps none or is read-only, or its
 * volume is a folder taken in place from another server, which an existing
 * share's status says by naming no way of taking them.
 */
function snapshotsUnavailable(
  share: Share | undefined,
  pool: { snapshots: boolean; readOnly?: boolean } | undefined,
  inPlace: boolean,
): Parameters<typeof m>[0] | undefined {
  if (inPlace) {
    return "shares.form.snapshotsFolder";
  }
  if (pool && !pool.snapshots) {
    return "shares.form.snapshotsUnavailable";
  }
  if (pool?.readOnly) {
    return "shares.form.snapshotsReadOnly";
  }
  if (share?.status?.volume && !share.status.snapshotsBy) {
    return "shares.form.snapshotsInPlace";
  }
  return undefined;
}

/** What is wrong with the form, field by field, before the server is asked. */
function problems(f: FormState, intl: ReturnType<typeof useIntl>) {
  const out: Partial<Record<"name" | "protocols" | "clients" | "timeMachine", string>> = {};
  if (f.name !== "" && (!namePattern.test(f.name) || reserved.includes(f.name.toLowerCase()))) {
    out.name = intl.formatMessage(m("shares.form.nameInvalid"));
  }
  if (!f.smb && !f.nfs && !f.webdav) {
    out.protocols = intl.formatMessage(m("shares.form.protocolsNeeded"));
  }
  if (f.nfs && !f.clients.some((c) => c.network.trim())) {
    out.clients = intl.formatMessage(m("shares.form.clientsNeeded"));
  }
  if (f.timeMachine && (!f.smb || f.readOnly || f.guest !== "off")) {
    out.timeMachine = intl.formatMessage(m("shares.form.timeMachineNeeds"));
  } else if (
    f.timeMachine &&
    (gigabytes(f.timeMachineMax) ?? 0) > (gigabytes(f.quota) ?? Infinity)
  ) {
    out.timeMachine = intl.formatMessage(m("shares.form.timeMachineTooBig"));
  }
  return out;
}

/**
 * Makes a share, or changes one: its name, where its data is and how much
 * it may hold, how it is reached and by whom, and what it keeps of what
 * people delete or change. Every change goes through its preview.
 */
function ShareForm() {
  const intl = useIntl();
  const params = useParams({ strict: false }) as { shareId?: string };
  const editing = params.shareId !== undefined;
  const existing = useShare(params.shareId);
  if (editing && (existing.isPending || !existing.kind)) {
    return <Skeleton className="mx-auto h-64 w-full max-w-3xl" />;
  }
  if (editing && (existing.isError || !existing.share)) {
    return (
      <ErrorState
        className="mx-auto max-w-3xl"
        title={intl.formatMessage(m("shares.share.failed"))}
        error={existing.error}
        headingLevel={1}
        onRetry={() => void existing.refetch()}
      />
    );
  }
  return <Form {...(existing.share ? { share: existing.share } : {})} />;
}

function Form({ share }: { share?: Share }) {
  const intl = useIntl();
  const api = useApi();
  const format = useFormat();
  const navigate = useNavigate();
  const kinds = useShareKinds();
  const owners = useOwners();
  const { users } = useShareUsers();
  const { groups } = useShareGroups();
  const search = useSearch({ strict: false }) as FolderSearch;
  const [id] = useState(() => share?.id ?? newResourceID("share"));
  const [form, setForm] = useState<FormState>(() => {
    if (share) {
      return fromShare(share);
    }
    return fromFolder(search) ?? blank;
  });
  // A folder shared where it is keeps its files as they are, so its pool,
  // quota and snapshots are settled, and only the server's own shares are.
  const inPlace = form.existing !== "";
  // An account's own people make shares for their account; an admin
  // makes the server's unless they choose an account.
  const owner = inPlace ? "" : form.owner || (share ? "" : owners.only);
  const pools = usePools(owner || undefined);
  const change = useChange({ onApplied: () => void navigate({ to: paths.share(id) }) });
  const set = <K extends keyof FormState>(key: K, value: FormState[K]) =>
    setForm((f) => ({ ...f, [key]: value }));
  const scope = ownerScope(owner);
  const ownUsers = users.filter((u) => sameScope(u.scope, scope));
  const ownGroups = groups.filter((g) => sameScope(g.scope, scope));
  const chosenPool = pools.data?.pools.find((p) => p.id === form.pool) ?? pools.data?.pools[0];
  // A share in a read-only pool is read-only until the pool is writable,
  // as the server holds it to, so guests can't write either.
  const frozen = Boolean(chosenPool?.readOnly);
  const settled: FormState = frozen
    ? { ...form, readOnly: true, guest: form.guest === "write" ? "read" : form.guest }
    : form;
  const found = problems(settled, intl);
  const ready = form.name !== "" && Object.keys(found).length === 0 && kinds.share !== undefined;
  const noSnapshots = snapshotsUnavailable(share, chosenPool, inPlace);
  // A share user or group is listed once, so each row offers those the
  // other rows don't name.
  const free =
    (row: number) =>
    ({ id: who }: { id: string }) =>
      !form.members.some((r, j) => j !== row && r.who === who);

  const submit = () => {
    const kind = kinds.share;
    if (!kind || !ready) {
      return;
    }
    const spec = toSpec(settled);
    if (share) {
      change.start(intl.formatMessage(m("shares.form.change"), { name: spec.name }), undefined, {
        send: (options) =>
          updateResource(api, kind, share.id, { spec, revision: share.revision }, options),
      });
      return;
    }
    change.start(intl.formatMessage(m("shares.form.create"), { name: spec.name }), undefined, {
      send: (options) =>
        createResource(
          api,
          kind,
          { id, spec, ...(owner ? { scope: { level: "account", id: owner } } : {}) },
          options,
        ),
    });
  };

  return (
    <div className="mx-auto flex max-w-3xl flex-col gap-6">
      <header className="flex flex-col gap-3">
        <Link
          activeOptions={{ exact: true }}
          to={share ? paths.share(share.id) : paths.shares}
          className="flex w-fit items-center gap-1 text-muted-foreground text-sm hover:text-foreground"
        >
          <ArrowLeft className="size-4 rtl:rotate-180" aria-hidden="true" />
          {intl.formatMessage(m(share ? "shares.form.backToShare" : "shares.form.back"))}
        </Link>
        <div className="flex flex-col gap-1">
          <h1 className="font-semibold text-2xl">
            {share
              ? intl.formatMessage(m("shares.form.editTitle"), { name: share.spec.name })
              : intl.formatMessage(m("shares.form.title"))}
          </h1>
          <p className="text-muted-foreground">
            {intl.formatMessage(m("shares.form.description"))}
          </p>
        </div>
      </header>

      <Card>
        <CardHeader>
          <CardTitle>{intl.formatMessage(m("shares.form.what"))}</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          {inPlace ? (
            <Alert tone="info" title={intl.formatMessage(m("shares.form.inPlaceTitle"))}>
              <p>
                {intl.formatMessage(m("shares.form.inPlace"), {
                  path: form.existing,
                  folder: (chunks: ReactNode[]) => (
                    <span className="break-all font-mono" translate="no">
                      {chunks}
                    </span>
                  ),
                })}
              </p>
              {frozen ? (
                <p className="mt-1">{intl.formatMessage(m("shares.form.inPlaceReadOnly"))}</p>
              ) : null}
            </Alert>
          ) : null}
          {!share && owners.choose && !inPlace ? (
            <OwnerField
              value={form.owner}
              accounts={owners.accounts}
              description={intl.formatMessage(m("shares.form.ownerHelp"))}
              onChange={(account) =>
                setForm((f) => ({
                  ...f,
                  owner: account,
                  pool: "",
                  members: [],
                  nfs: account ? false : f.nfs,
                }))
              }
            />
          ) : null}
          <Field
            label={intl.formatMessage(m("shares.form.name"))}
            description={intl.formatMessage(m("shares.form.nameHelp"))}
            error={found.name}
          >
            {(control) => (
              <Input
                {...control}
                value={form.name}
                placeholder={intl.formatMessage(m("shares.form.namePlaceholder"))}
                onChange={(e) => set("name", e.target.value.trim())}
                spellCheck={false}
                translate="no"
                className="max-w-md"
              />
            )}
          </Field>
          <Field label={intl.formatMessage(m("shares.form.descriptionField"))}>
            {(control) => (
              <Input
                {...control}
                value={form.description}
                maxLength={200}
                placeholder={intl.formatMessage(m("shares.form.descriptionPlaceholder"))}
                onChange={(e) => set("description", e.target.value)}
              />
            )}
          </Field>
          {pools.isPending ? (
            <Skeleton className="h-16 w-full" />
          ) : pools.isError ? (
            <ErrorState
              title={intl.formatMessage(m("shares.form.poolsFailed"))}
              error={pools.error}
              onRetry={() => void pools.refetch()}
            />
          ) : !pools.data.available || pools.data.pools.length === 0 ? (
            <EmptyState
              icon={FolderTree}
              title={intl.formatMessage(m("shares.form.noPools"))}
              description={intl.formatMessage(m("shares.form.noPoolsHelp"))}
            />
          ) : (
            <Field
              label={intl.formatMessage(m("shares.form.pool"))}
              description={intl.formatMessage(
                m(inPlace ? "shares.form.poolInPlace" : "shares.form.poolHelp"),
              )}
            >
              {(control) => (
                <Select
                  value={form.pool || chosenPool?.id || ""}
                  onValueChange={(v) => set("pool", v)}
                  disabled={share !== undefined || inPlace}
                >
                  <SelectTrigger {...control} className="max-w-md">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {pools.data.pools.map((p) => (
                      <SelectItem
                        key={p.id}
                        value={p.id}
                        disabled={Boolean(p.readOnly) && !(inPlace && p.id === form.pool)}
                      >
                        {intl.formatMessage(m("shares.form.poolChoice"), {
                          name: p.name,
                          free: format.bytes(p.freeBytes, { binary: true }),
                        })}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              )}
            </Field>
          )}
          <Field
            label={intl.formatMessage(m("shares.form.quota"))}
            description={intl.formatMessage(
              m(
                inPlace
                  ? "shares.form.quotaInPlace"
                  : chosenPool && !chosenPool.quotas
                    ? "shares.form.quotaUnavailable"
                    : "shares.form.quotaHelp",
              ),
            )}
          >
            {(control) => (
              <Input
                {...control}
                inputMode="decimal"
                value={inPlace ? "" : form.quota}
                disabled={inPlace || (chosenPool !== undefined && !chosenPool.quotas)}
                placeholder={intl.formatMessage(m("shares.form.noLimit"))}
                onChange={(e) => set("quota", e.target.value)}
                className="max-w-40"
              />
            )}
          </Field>
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle>{intl.formatMessage(m("shares.form.how"))}</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <fieldset className="flex flex-col gap-3">
            <legend className="mb-1 font-medium text-sm">
              {intl.formatMessage(m("shares.form.protocols"))}
            </legend>
            {(["smb", "nfs", "webdav"] as const).map((p) =>
              p === "nfs" && owner ? null : (
                <div key={p} className="flex items-start gap-2">
                  <Checkbox
                    id={`protocol-${p}`}
                    checked={form[p]}
                    onCheckedChange={(v) => set(p, v === true)}
                  />
                  <div className="flex flex-col gap-0.5">
                    <Label htmlFor={`protocol-${p}`}>
                      {intl.formatMessage(m("shares.protocol"), { protocol: p })}
                    </Label>
                    <p className="text-muted-foreground text-xs">
                      {intl.formatMessage(m("shares.form.protocolHelp"), { protocol: p })}
                    </p>
                  </div>
                </div>
              ),
            )}
            {found.protocols ? (
              <p className="text-danger text-xs" role="alert">
                {found.protocols}
              </p>
            ) : null}
          </fieldset>

          <fieldset className="flex flex-col gap-3">
            <legend className="mb-1 font-medium text-sm">
              {intl.formatMessage(m("shares.form.access"))}
            </legend>
            <p className="text-muted-foreground text-xs">
              {intl.formatMessage(m("shares.form.accessHelp"))}
            </p>
            {form.members.map((row, i) => (
              <div key={row.key} className="flex flex-wrap items-center gap-2">
                <Select
                  value={row.who}
                  onValueChange={(v) =>
                    set(
                      "members",
                      form.members.map((r, j) => (j === i ? { ...r, who: v } : r)),
                    )
                  }
                >
                  <SelectTrigger
                    className="w-56"
                    aria-label={intl.formatMessage(m("shares.form.member"), { n: i + 1 })}
                  >
                    <SelectValue placeholder={intl.formatMessage(m("shares.form.chooseMember"))} />
                  </SelectTrigger>
                  <SelectContent>
                    {ownUsers.filter(free(i)).map((u) => (
                      <SelectItem key={u.id} value={u.id}>
                        {intl.formatMessage(m("shares.form.userChoice"), {
                          name: u.spec.fullName || u.spec.name,
                        })}
                      </SelectItem>
                    ))}
                    {ownGroups.filter(free(i)).map((g) => (
                      <SelectItem key={g.id} value={g.id}>
                        {intl.formatMessage(m("shares.form.groupChoice"), { name: g.spec.name })}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
                <Select
                  value={row.access}
                  onValueChange={(v) =>
                    set(
                      "members",
                      form.members.map((r, j) => (j === i ? { ...r, access: v as Access } : r)),
                    )
                  }
                >
                  <SelectTrigger
                    className="w-44"
                    aria-label={intl.formatMessage(m("shares.form.memberAccess"), { n: i + 1 })}
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    <SelectItem value="read">
                      {intl.formatMessage(m("shares.access.read"))}
                    </SelectItem>
                    <SelectItem value="write">
                      {intl.formatMessage(m("shares.access.write"))}
                    </SelectItem>
                  </SelectContent>
                </Select>
                <Button
                  variant="ghost"
                  size="icon-sm"
                  aria-label={intl.formatMessage(m("shares.form.removeMember"), { n: i + 1 })}
                  onClick={() =>
                    set(
                      "members",
                      form.members.filter((_, j) => j !== i),
                    )
                  }
                >
                  <Trash2 aria-hidden="true" />
                </Button>
              </div>
            ))}
            <div className="flex flex-wrap items-center gap-3">
              <Button
                variant="outline"
                size="sm"
                disabled={ownUsers.length + ownGroups.length === 0}
                onClick={() =>
                  set("members", [...form.members, { key: rowKey(), who: "", access: "read" }])
                }
              >
                <Plus aria-hidden="true" />
                {intl.formatMessage(m("shares.form.addMember"))}
              </Button>
              <Link to={paths.users} className="text-primary text-sm hover:underline">
                {intl.formatMessage(m("shares.form.manageUsers"))}
              </Link>
            </div>
          </fieldset>

          {form.smb || form.webdav ? (
            <fieldset className="flex flex-col gap-2">
              <legend className="mb-1 font-medium text-sm">
                {intl.formatMessage(m("shares.form.guests"))}
              </legend>
              <RadioGroup
                value={settled.guest}
                onValueChange={(v) => set("guest", v as Guest)}
                className="flex flex-col gap-2"
              >
                {(["off", "read", "write"] as const).map((g) => (
                  <div key={g} className="flex items-center gap-2">
                    <RadioGroupItem
                      id={`guest-${g}`}
                      value={g}
                      disabled={g === "write" && settled.readOnly}
                    />
                    <Label htmlFor={`guest-${g}`} className="font-normal">
                      {intl.formatMessage(m("shares.form.guest"), { guest: g })}
                    </Label>
                  </div>
                ))}
              </RadioGroup>
              {form.guest !== "off" && form.webdav ? (
                <p className="text-muted-foreground text-xs">
                  {intl.formatMessage(m("shares.form.guestsWebDAV"))}
                </p>
              ) : null}
            </fieldset>
          ) : null}

          <Toggle
            id="read-only"
            checked={settled.readOnly}
            disabled={frozen}
            onChange={(v) =>
              setForm((f) => ({
                ...f,
                readOnly: v,
                guest: v && f.guest === "write" ? "read" : f.guest,
              }))
            }
            label={intl.formatMessage(m("shares.form.readOnly"))}
            help={intl.formatMessage(
              m(frozen ? "shares.form.readOnlyPool" : "shares.form.readOnlyHelp"),
            )}
          />
          <Toggle
            id="hidden"
            checked={form.hidden}
            onChange={(v) => set("hidden", v)}
            label={intl.formatMessage(m("shares.form.hidden"))}
            help={intl.formatMessage(m("shares.form.hiddenHelp"))}
          />
        </CardContent>
      </Card>

      <Card>
        <CardHeader>
          <CardTitle>{intl.formatMessage(m("shares.form.keeping"))}</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <Toggle
            id="time-machine"
            checked={form.timeMachine}
            onChange={(v) => set("timeMachine", v)}
            label={intl.formatMessage(m("shares.form.timeMachine"))}
            help={intl.formatMessage(m("shares.form.timeMachineHelp"))}
            {...(found.timeMachine ? { error: found.timeMachine } : {})}
          />
          {form.timeMachine ? (
            <Field
              label={intl.formatMessage(m("shares.form.timeMachineMax"))}
              description={intl.formatMessage(m("shares.form.timeMachineMaxHelp"))}
            >
              {(control) => (
                <Input
                  {...control}
                  inputMode="decimal"
                  value={form.timeMachineMax}
                  placeholder={intl.formatMessage(m("shares.form.quotaPlaceholder"))}
                  onChange={(e) => set("timeMachineMax", e.target.value)}
                  className="max-w-40"
                />
              )}
            </Field>
          ) : null}
          <Toggle
            id="recycle"
            checked={form.recycle}
            disabled={!form.smb}
            onChange={(v) => set("recycle", v)}
            label={intl.formatMessage(m("shares.form.recycle"))}
            help={intl.formatMessage(m("shares.form.recycleHelp"))}
          />
          {form.recycle && form.smb ? (
            <Field
              label={intl.formatMessage(m("shares.form.keepDays"))}
              description={intl.formatMessage(m("shares.form.keepDaysHelp"))}
            >
              {(control) => (
                <Input
                  {...control}
                  inputMode="numeric"
                  value={form.keepDays}
                  onChange={(e) => set("keepDays", e.target.value.replace(/\D/g, ""))}
                  className="max-w-24"
                />
              )}
            </Field>
          ) : null}
          <Toggle
            id="snapshots"
            checked={form.snapshots}
            disabled={noSnapshots !== undefined && !form.snapshots}
            onChange={(v) => set("snapshots", v)}
            label={intl.formatMessage(m("shares.form.snapshots"))}
            help={intl.formatMessage(m(noSnapshots ?? "shares.form.snapshotsHelp"))}
          />
          {form.snapshots ? (
            <div className="flex flex-wrap gap-4">
              <Field label={intl.formatMessage(m("shares.form.schedule"))}>
                {(control) => (
                  <Select
                    value={form.schedule}
                    onValueChange={(v) => set("schedule", v as Schedule)}
                  >
                    <SelectTrigger {...control} className="w-40">
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {(["hourly", "daily", "weekly"] as const).map((s) => (
                        <SelectItem key={s} value={s}>
                          {intl.formatMessage(m("shares.schedule"), { schedule: s })}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                )}
              </Field>
              <Field label={intl.formatMessage(m("shares.form.keep"))}>
                {(control) => (
                  <Input
                    {...control}
                    inputMode="numeric"
                    value={form.keep}
                    onChange={(e) => set("keep", e.target.value.replace(/\D/g, ""))}
                    className="w-24"
                  />
                )}
              </Field>
            </div>
          ) : null}
        </CardContent>
      </Card>

      {form.nfs && !owner ? (
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("shares.form.nfs"))}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("shares.form.nfsHelp"))}
            </p>
            {form.clients.map((c, i) => (
              <div key={c.key} className="flex flex-wrap items-center gap-2">
                <Input
                  value={c.network}
                  placeholder="192.168.1.0/24"
                  aria-label={intl.formatMessage(m("shares.form.clientNetwork"), { n: i + 1 })}
                  onChange={(e) =>
                    set(
                      "clients",
                      form.clients.map((x, j) =>
                        j === i ? { ...x, network: e.target.value.trim() } : x,
                      ),
                    )
                  }
                  className="w-56 font-mono"
                  spellCheck={false}
                  translate="no"
                />
                <Select
                  value={c.squash}
                  onValueChange={(v) =>
                    set(
                      "clients",
                      form.clients.map((x, j) => (j === i ? { ...x, squash: v as Squash } : x)),
                    )
                  }
                >
                  <SelectTrigger
                    className="w-56"
                    aria-label={intl.formatMessage(m("shares.form.clientSquash"), { n: i + 1 })}
                  >
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {(["all", "root", "none"] as const).map((s) => (
                      <SelectItem key={s} value={s}>
                        {intl.formatMessage(m("shares.squash"), { squash: s })}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
                <div className="flex items-center gap-2">
                  <Checkbox
                    id={`client-ro-${i}`}
                    checked={c.readOnly}
                    onCheckedChange={(v) =>
                      set(
                        "clients",
                        form.clients.map((x, j) => (j === i ? { ...x, readOnly: v === true } : x)),
                      )
                    }
                  />
                  <Label htmlFor={`client-ro-${i}`} className="font-normal">
                    {intl.formatMessage(m("shares.form.clientReadOnly"))}
                  </Label>
                </div>
                <Button
                  variant="ghost"
                  size="icon-sm"
                  aria-label={intl.formatMessage(m("shares.form.removeClient"), { n: i + 1 })}
                  onClick={() =>
                    set(
                      "clients",
                      form.clients.filter((_, j) => j !== i),
                    )
                  }
                >
                  <Trash2 aria-hidden="true" />
                </Button>
              </div>
            ))}
            <div>
              <Button
                variant="outline"
                size="sm"
                onClick={() =>
                  set("clients", [
                    ...form.clients,
                    { key: rowKey(), network: "", readOnly: false, squash: "all" },
                  ])
                }
              >
                <Plus aria-hidden="true" />
                {intl.formatMessage(m("shares.form.addClient"))}
              </Button>
            </div>
            {form.clients.some((c) => c.squash !== "all") ? (
              <p className="text-muted-foreground text-sm">
                {intl.formatMessage(m("shares.form.keptIDs"))}
              </p>
            ) : null}
            {found.clients ? (
              <p className="text-danger text-xs" role="alert">
                {found.clients}
              </p>
            ) : null}
          </CardContent>
        </Card>
      ) : null}

      {form.webdav ? (
        <Alert tone="info">{intl.formatMessage(m("shares.form.webdavNote"))}</Alert>
      ) : null}

      <div className="flex flex-wrap items-center gap-3">
        <Button disabled={!ready} onClick={submit}>
          {intl.formatMessage(m(share ? "shares.form.save" : "shares.form.submit"))}
        </Button>
        <Button asChild variant="ghost">
          <Link activeOptions={{ exact: true }} to={share ? paths.share(share.id) : paths.shares}>
            {intl.formatMessage(m("shares.form.cancel"))}
          </Link>
        </Button>
      </div>
      {change.dialog}
    </div>
  );
}

/** A switch with its label and what it does. */
function Toggle({
  id,
  checked,
  disabled,
  onChange,
  label,
  help,
  error,
}: {
  id: string;
  checked: boolean;
  disabled?: boolean;
  onChange: (value: boolean) => void;
  label: string;
  help: string;
  error?: string;
}) {
  return (
    <div className="flex items-start gap-3">
      <Switch
        id={id}
        checked={checked}
        onCheckedChange={onChange}
        aria-describedby={`${id}-help`}
        {...(disabled ? { disabled } : {})}
      />
      <div className="flex flex-col gap-0.5">
        <Label htmlFor={id}>{label}</Label>
        <p id={`${id}-help`} className="text-muted-foreground text-xs">
          {help}
        </p>
        {error ? (
          <p className="text-danger text-xs" role="alert">
            {error}
          </p>
        ) : null}
      </div>
    </div>
  );
}

export default withScreenMessages(ShareForm);
