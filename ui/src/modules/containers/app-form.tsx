import { useNavigate } from "@tanstack/react-router";
import { Plus, Trash2 } from "lucide-react";
import { type FormEvent, type ReactNode, useId, useState } from "react";
import { useIntl } from "react-intl";
import { isOn, useModuleStates } from "@/app/modules";
import { useChangeFlow } from "@/app/screens/changes/flow";
import { createResource, updateResource } from "@/app/screens/resources/api";
import type { Kind, Resource } from "@/app/screens/resources/kinds";
import { resourcePath, resourceTitle, useKinds } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import {
  Alert,
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input, Textarea } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { ErrorState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import { AccessChoice, CheckField, RiskWarnings } from "./checks";
import { ProblemAlert, RegistryFields, ReviewDialog, VarsField } from "./components";
import { messages as m, selectKey } from "./messages";
import {
  type AppDraft,
  type AppSpec,
  accountPort,
  accountPortRange,
  appRisks,
  checkDraft,
  databaseFamilies,
  draftFromSpec,
  draftOK,
  maxNetworks,
  type Owner,
  type PortRow,
  portNumber,
  rowKey,
  scopeOf,
  specFromDraft,
  suggestName,
  type VolumeRow,
  volumePathOK,
  volumeSourceOK,
} from "./model";
import { ChoiceField } from "./select-fields";

const policies = ["notify", "manual", "auto"] as const;
const restarts = ["default", "unless-stopped", "always", "on-failure", "no"] as const;
const modes = ["bridge", "network", "host", "none"] as const;
const volumeTypes = ["data", "host", "tmpfs"] as const;
const healthModes = ["image", "shell", "off"] as const;

/** A group of fields with a heading and help. */
function Group({
  title,
  description,
  children,
}: {
  title: string;
  description?: string;
  children: ReactNode;
}) {
  const id = useId();
  return (
    <fieldset
      className="flex flex-col gap-3"
      aria-describedby={description ? `${id}-help` : undefined}
    >
      <legend className="mb-1 font-medium text-sm">{title}</legend>
      {description ? (
        <p id={`${id}-help`} className="text-muted-foreground text-xs">
          {description}
        </p>
      ) : null}
      {children}
    </fieldset>
  );
}

/**
 * The ports an app publishes, a row each, with the address and who the
 * firewall lets reach those that are open; an account's open on the
 * addresses the account is reached at. A field's problem shows once the
 * person has left it, or sent the form.
 */
function PortRows({
  rows,
  badAddress,
  badFrom,
  seen,
  onLeave,
  onChange,
  account,
}: {
  rows: PortRow[];
  /** The rows whose address isn't one. */
  badAddress: readonly number[];
  /** The rows whose networks aren't ones. */
  badFrom: readonly number[];
  seen: (field: string) => boolean;
  onLeave: (field: string) => void;
  onChange: (rows: PortRow[]) => void;
  account: boolean;
}) {
  const intl = useIntl();
  const set = (i: number, patch: Partial<PortRow>) =>
    onChange(rows.map((r, j) => (j === i ? { ...r, ...patch } : r)));
  const label = (field: string, row: number) => intl.formatMessage(m.rowField, { field, row });
  const at = (row: PortRow, field: "host" | "container" | "address" | "from") =>
    `ports.${row.key}.${field}`;
  const badHost = rows.flatMap((r, i) =>
    seen(at(r, "host")) && portNumber(r.host) === undefined ? [i] : [],
  );
  const badContainer = rows.flatMap((r, i) =>
    seen(at(r, "container")) && portNumber(r.container) === undefined ? [i] : [],
  );
  const shownAddress = badAddress.filter((i) => {
    const r = rows[i];
    return r !== undefined && seen(at(r, "address"));
  });
  const shownFrom = badFrom.filter((i) => {
    const r = rows[i];
    return r !== undefined && seen(at(r, "from"));
  });
  // An account's apps publish only in the accounts' range.
  const outside = account
    ? rows.flatMap((r, i) => {
        const n = portNumber(r.host);
        return n !== undefined && !accountPort(n) && seen(at(r, "host")) ? [i] : [];
      })
    : [];
  return (
    <div className="flex flex-col gap-2">
      {account ? (
        <p className="text-muted-foreground text-xs">
          {intl.formatMessage(m.portsAccount, accountPortRange)}
        </p>
      ) : null}
      {rows.map((row, i) => (
        <div key={row.key} className="flex flex-wrap items-center gap-2">
          <Input
            value={row.host}
            onChange={(e) => set(i, { host: e.target.value })}
            onBlur={() => onLeave(at(row, "host"))}
            inputMode="numeric"
            className="w-28"
            placeholder={intl.formatMessage(m.portHost)}
            aria-label={label(intl.formatMessage(m.portHost), i + 1)}
            {...(badHost.includes(i) || outside.includes(i) ? { "aria-invalid": true } : {})}
          />
          <span aria-hidden="true">:</span>
          <Input
            value={row.container}
            onChange={(e) => set(i, { container: e.target.value })}
            onBlur={() => onLeave(at(row, "container"))}
            inputMode="numeric"
            className="w-28"
            placeholder={intl.formatMessage(m.portContainer)}
            aria-label={label(intl.formatMessage(m.portContainer), i + 1)}
            {...(badContainer.includes(i) ? { "aria-invalid": true } : {})}
          />
          <Select
            value={row.protocol}
            onValueChange={(v) => set(i, { protocol: v === "udp" ? "udp" : "tcp" })}
          >
            <SelectTrigger
              className="w-24"
              aria-label={label(intl.formatMessage(m.protocol), i + 1)}
            >
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="tcp">TCP</SelectItem>
              <SelectItem value="udp">UDP</SelectItem>
            </SelectContent>
          </Select>
          <CheckField
            checked={row.open}
            onChange={(open) => set(i, { open })}
            label={intl.formatMessage(m.portOpen)}
          />
          {row.open && !account ? (
            <Input
              value={row.address}
              onChange={(e) => set(i, { address: e.target.value })}
              onBlur={() => onLeave(at(row, "address"))}
              className="w-44 font-mono"
              spellCheck={false}
              autoComplete="off"
              translate="no"
              placeholder={intl.formatMessage(m.portAddressEvery)}
              aria-label={label(intl.formatMessage(m.portAddress), i + 1)}
              {...(shownAddress.includes(i) ? { "aria-invalid": true } : {})}
            />
          ) : null}
          {row.open ? (
            <Input
              value={row.from}
              onChange={(e) => set(i, { from: e.target.value })}
              onBlur={() => onLeave(at(row, "from"))}
              className="min-w-48 flex-1 font-mono"
              spellCheck={false}
              autoComplete="off"
              translate="no"
              placeholder={intl.formatMessage(m.portFromEveryone)}
              aria-label={label(intl.formatMessage(m.portFrom), i + 1)}
              {...(shownFrom.includes(i) ? { "aria-invalid": true } : {})}
            />
          ) : null}
          <Button
            type="button"
            variant="ghost"
            size="icon-sm"
            aria-label={intl.formatMessage(m.removeRow, { row: i + 1 })}
            onClick={() => onChange(rows.filter((_, j) => j !== i))}
          >
            <Trash2 aria-hidden="true" />
          </Button>
        </div>
      ))}
      {badHost.length > 0 || badContainer.length > 0 ? (
        <p className="text-danger text-xs" role="alert">
          {intl.formatMessage(m.portsBad)}
        </p>
      ) : null}
      {shownAddress.length > 0 ? (
        <p className="text-danger text-xs" role="alert">
          {intl.formatMessage(m.portsAddressBad)}
        </p>
      ) : null}
      {shownFrom.length > 0 ? (
        <p className="text-danger text-xs" role="alert">
          {intl.formatMessage(m.portsFromBad, { max: maxNetworks })}
        </p>
      ) : null}
      {outside.length > 0 ? (
        <p className="text-danger text-xs">
          {intl.formatMessage(m.portsOutside, accountPortRange)}
        </p>
      ) : null}
      <Button
        type="button"
        variant="outline"
        size="sm"
        className="self-start"
        onClick={() =>
          onChange([
            ...rows,
            {
              key: rowKey(),
              host: "",
              container: "",
              protocol: "tcp",
              open: false,
              address: "",
              from: "",
            },
          ])
        }
      >
        <Plus aria-hidden="true" />
        {intl.formatMessage(m.addPort)}
      </Button>
    </div>
  );
}

/** A file share an app may mount, as the volume rows offer it. */
interface ShareChoice {
  id: string;
  title: string;
}

/**
 * What an app keeps and mounts, a row each. File shares are offered to the
 * server's apps while the module that keeps them is on. A field's problem
 * shows once the person has left it, or sent the form.
 */
function VolumeRows({
  rows,
  seen,
  onLeave,
  onChange,
  shares,
}: {
  rows: VolumeRow[];
  seen: (field: string) => boolean;
  onLeave: (field: string) => void;
  onChange: (rows: VolumeRow[]) => void;
  shares: readonly ShareChoice[] | undefined;
}) {
  const intl = useIntl();
  const types = shares ? [...volumeTypes, "share" as const] : volumeTypes;
  const set = (i: number, patch: Partial<VolumeRow>) =>
    onChange(rows.map((r, j) => (j === i ? { ...r, ...patch } : r)));
  const label = (field: string, row: number) => intl.formatMessage(m.rowField, { field, row });
  const at = (row: VolumeRow, field: "source" | "share" | "path") => `volumes.${row.key}.${field}`;
  const badSource = rows.flatMap((r, i) =>
    !volumeSourceOK(r) && seen(at(r, r.type === "share" ? "share" : "source")) ? [i] : [],
  );
  const badPath = rows.flatMap((r, i) => (!volumePathOK(r) && seen(at(r, "path")) ? [i] : []));
  return (
    <div className="flex flex-col gap-3">
      {rows.map((row, i) => (
        <div key={row.key} className="flex flex-col gap-2 rounded-md border border-border p-3">
          <div className="flex flex-wrap items-center gap-2">
            <Select
              value={row.type}
              onValueChange={(v) => set(i, { type: v as VolumeRow["type"] })}
              disabled={row.type === "share" && !shares}
            >
              <SelectTrigger
                className="w-44"
                aria-label={label(intl.formatMessage(m.volumeType), i + 1)}
              >
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                {(row.type === "share" && !shares ? (["share"] as const) : types).map((t) => (
                  <SelectItem key={t} value={t}>
                    {intl.formatMessage(m.volumeTypeName, { type: t })}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
            {row.type === "share" && shares ? (
              <Select value={row.share} onValueChange={(share) => set(i, { share })}>
                <SelectTrigger
                  className="min-w-40 flex-1"
                  aria-label={label(intl.formatMessage(m.volumeShare), i + 1)}
                  {...(badSource.includes(i) ? { "aria-invalid": true } : {})}
                >
                  <SelectValue placeholder={intl.formatMessage(m.volumeShareChoose)} />
                </SelectTrigger>
                <SelectContent>
                  {shares.map((sh) => (
                    <SelectItem key={sh.id} value={sh.id}>
                      {sh.title}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            ) : null}
            {row.type === "share" ? (
              <Input
                value={row.folder}
                onChange={(e) => set(i, { folder: e.target.value })}
                className="min-w-40 flex-1 font-mono"
                spellCheck={false}
                translate="no"
                placeholder={intl.formatMessage(m.volumeFolderAll)}
                aria-label={label(intl.formatMessage(m.volumeFolder), i + 1)}
              />
            ) : null}
            {row.type === "data" || row.type === "host" ? (
              <Input
                value={row.type === "data" ? row.name : row.source}
                onChange={(e) =>
                  set(
                    i,
                    row.type === "data" ? { name: e.target.value } : { source: e.target.value },
                  )
                }
                onBlur={() => onLeave(at(row, "source"))}
                className="min-w-40 flex-1 font-mono"
                spellCheck={false}
                translate="no"
                placeholder={row.type === "data" ? "config" : "/mnt/racksail/tank/media"}
                aria-label={label(intl.formatMessage(m.volumeSource), i + 1)}
                {...(badSource.includes(i) ? { "aria-invalid": true } : {})}
              />
            ) : null}
            <Input
              value={row.path}
              onChange={(e) => set(i, { path: e.target.value })}
              onBlur={() => onLeave(at(row, "path"))}
              className="min-w-40 flex-1 font-mono"
              spellCheck={false}
              translate="no"
              placeholder="/config"
              aria-label={label(intl.formatMessage(m.volumePath), i + 1)}
              {...(badPath.includes(i) ? { "aria-invalid": true } : {})}
            />
            <Button
              type="button"
              variant="ghost"
              size="icon-sm"
              aria-label={intl.formatMessage(m.removeRow, { row: i + 1 })}
              onClick={() => onChange(rows.filter((_, j) => j !== i))}
            >
              <Trash2 aria-hidden="true" />
            </Button>
          </div>
          <div className="flex flex-wrap gap-4">
            {row.type === "tmpfs" ? null : (
              <CheckField
                checked={row.readOnly}
                onChange={(readOnly) => set(i, { readOnly })}
                label={intl.formatMessage(m.volumeReadOnly)}
              />
            )}
            {row.type === "data" ? (
              <CheckField
                checked={row.exclude}
                onChange={(exclude) => set(i, { exclude })}
                label={intl.formatMessage(m.volumeExclude)}
              />
            ) : null}
          </div>
        </div>
      ))}
      {badSource.length > 0 || badPath.length > 0 ? (
        <p className="text-danger text-xs" role="alert">
          {intl.formatMessage(m.volumesBad)}
        </p>
      ) : null}
      <Button
        type="button"
        variant="outline"
        size="sm"
        className="self-start"
        onClick={() =>
          onChange([
            ...rows,
            {
              key: rowKey(),
              type: "data",
              name: "",
              source: "",
              share: "",
              folder: "",
              path: "",
              readOnly: false,
              exclude: false,
            },
          ])
        }
      >
        <Plus aria-hidden="true" />
        {intl.formatMessage(m.addVolume)}
      </Button>
    </div>
  );
}

/**
 * An app's settings: its image and name, ports, volumes, variables, web
 * interface and updates, with the settings that need care under More
 * settings and a warning to accept before they go ahead. A new app is
 * created, and its screen opens once the change applies; the settings of
 * an app that is there change from the revision the form started from,
 * so someone else's change in between isn't quietly undone. Either way the
 * change goes through its preview.
 */
export function AppForm({
  kind,
  networkKind,
  owner,
  initial,
  onCancel,
  before,
  existing,
  onSaved,
}: {
  kind: Kind;
  networkKind: Kind | undefined;
  owner: Owner;
  initial: AppDraft;
  onCancel: () => void;
  /** What shows above the fields, such as the template's warnings. */
  before?: ReactNode;
  /** The app whose settings change, when the form isn't for a new one. */
  existing?: Resource;
  /** What happens once a change of an existing app applied. */
  onSaved?: () => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const errorId = useId();
  const editing = existing !== undefined;
  const [draft, setDraft] = useState<AppDraft>(initial);
  const [named, setNamed] = useState(editing || initial.name !== "");
  const [revision, setRevision] = useState(existing?.revision);
  const [dropSecrets, setDropSecrets] = useState(false);
  const [tried, setTried] = useState(false);
  // The fields the person has left, whose problems show from then on.
  const [left, setLeft] = useState<ReadonlySet<string>>(() => new Set());
  const [error, setError] = useState<unknown>(null);
  const [open, setOpen] = useState(false);
  const networks = useResourceList(networkKind);
  const kinds = useKinds();
  const states = useModuleStates();
  const shareKind = isOn(states, "shares")
    ? kinds.data?.find((k) => k.name === "shares.share")
    : undefined;
  const shareList = useResourceList(shareKind);
  const databasesOn = isOn(states, "databases");
  // The families the form offers, and the app's own when it is another.
  const databaseChoices = [
    "",
    ...databaseFamilies,
    ...(draft.database.family !== "" &&
    !(databaseFamilies as readonly string[]).includes(draft.database.family)
      ? [draft.database.family]
      : []),
  ];
  // The server's apps mount the server's shares. An account's apps mount
  // none: they run as the account's user, who can't reach a share's files.
  const shareChoices =
    shareKind && owner.level === "server"
      ? (shareList.data?.items ?? [])
          .filter((r) => !r.deletedAt && r.scope.level === "server")
          .map((r) => ({ id: r.id, title: resourceTitle(shareKind, r) }))
      : undefined;
  const account = owner.level === "account";
  const flow = useChangeFlow({
    onApplied: (cs: ChangeSet) => {
      if (existing) {
        onSaved?.();
        return;
      }
      const id = cs.changes?.[0]?.id;
      if (id) {
        void navigate({ to: resourcePath(kind, id) });
      }
    },
  });
  const set = (patch: Partial<AppDraft>) => setDraft((d) => ({ ...d, ...patch }));
  const was = existing?.spec as AppSpec | undefined;
  const keptSecrets = was?.secretEnv ? (was.secretEnvNames ?? []) : [];
  const moved = existing !== undefined && revision !== existing.revision;
  const problems = checkDraft(draft);
  // A field's problem shows once the person has left it, or sent the form,
  // never while it is empty or half typed.
  const seen = (field: string) => tried || left.has(field);
  const leave = (field: string) =>
    setLeft((was) => (was.has(field) ? was : new Set(was).add(field)));
  const owned = (networks.data?.items ?? []).filter(
    (n) => n.scope.level === owner.level && (owner.level === "server" || n.scope.id === owner.id),
  );
  const needed = appRisks({
    privileged: !account && draft.privileged,
    dockerSocket: !account && draft.dockerSocket,
    network: { mode: account && draft.networkMode === "host" ? "bridge" : draft.networkMode },
  });

  // Starts again from the app's latest settings, as someone else left them.
  const restart = () => {
    if (!existing) {
      return;
    }
    setDraft(draftFromSpec(existing.spec as AppSpec));
    setRevision(existing.revision);
    setDropSecrets(false);
    setError(null);
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setTried(true);
    setError(null);
    if (!draftOK(checkDraft(draft))) {
      return;
    }
    // The network the field shows when none was chosen yet.
    const chosen =
      draft.networkMode === "network" && !draft.network && owned[0]
        ? { ...draft, network: owned[0].id }
        : draft;
    const { spec, secretEnv, registryPassword } = specFromDraft(chosen, account);
    // Secret variables nobody typed again stay as they are.
    if (secretEnv === undefined && !dropSecrets && was?.secretEnv) {
      spec.secretEnv = was.secretEnv;
      if (was.secretEnvNames?.length) {
        spec.secretEnvNames = was.secretEnvNames;
      }
    }
    const values: Record<string, string> = {
      ...(secretEnv !== undefined ? { secretEnv } : {}),
      ...(registryPassword !== undefined ? { "registry.password": registryPassword } : {}),
    };
    const carriesSecrets = Object.keys(values).length > 0;
    const secrets = carriesSecrets ? { secrets: values } : {};
    setOpen(true);
    try {
      await flow.preview({
        carriesSecrets,
        send: (options) =>
          existing
            ? updateResource(api, kind, existing.id, { spec, revision, ...secrets }, options)
            : createResource(api, kind, { spec, scope: scopeOf(owner), ...secrets }, options),
      });
    } catch (err) {
      setOpen(false);
      flow.reset();
      setError(err);
    }
  };

  return (
    <Form className="flex flex-col gap-6" onSubmit={(e) => void submit(e)}>
      {before}
      {moved ? (
        <Alert
          tone="warning"
          actions={
            <Button type="button" variant="outline" size="sm" onClick={restart}>
              {intl.formatMessage(m.editRestart)}
            </Button>
          }
        >
          {intl.formatMessage(m.editMoved)}
        </Alert>
      ) : null}
      {error ? <ProblemAlert error={error} id={errorId} /> : null}
      {networks.isError ? (
        <ErrorState
          title={intl.formatMessage(m.networksFailed)}
          error={networks.error}
          onRetry={() => void networks.refetch()}
        />
      ) : null}
      {shareKind && owner.level === "server" && shareList.isError ? (
        <ErrorState
          title={intl.formatMessage(m.sharesFailed)}
          error={shareList.error}
          onRetry={() => void shareList.refetch()}
        />
      ) : null}
      <div className="flex flex-col gap-4">
        <Field
          label={intl.formatMessage(m.image)}
          description={intl.formatMessage(m.imageHelp)}
          required
          requiredLabel={intl.formatMessage(m.required)}
          error={problems.image && seen("image") ? intl.formatMessage(m.imageMissing) : undefined}
        >
          <Input
            value={draft.image}
            onChange={(e) => {
              const image = e.target.value;
              set(named ? { image } : { image, name: suggestName(image) });
            }}
            onBlur={() => leave("image")}
            spellCheck={false}
            autoComplete="off"
            translate="no"
            className="font-mono"
            placeholder="jellyfin/jellyfin:latest"
          />
        </Field>
        <Field
          label={intl.formatMessage(m.formName)}
          description={intl.formatMessage(editing ? m.nameFixed : m.nameHelp)}
          required
          requiredLabel={intl.formatMessage(m.required)}
          error={
            !seen("name")
              ? undefined
              : problems.name === "missing"
                ? intl.formatMessage(m.nameMissing)
                : problems.name === "invalid"
                  ? intl.formatMessage(m.nameInvalid)
                  : undefined
          }
        >
          <Input
            value={draft.name}
            onChange={(e) => {
              setNamed(true);
              set({ name: e.target.value });
            }}
            onBlur={() => leave("name")}
            readOnly={editing}
            spellCheck={false}
            autoComplete="off"
            translate="no"
            className="max-w-md font-mono"
            maxLength={40}
          />
        </Field>
        <Field label={intl.formatMessage(m.formDescription)}>
          <Textarea
            value={draft.description}
            onChange={(e) => set({ description: e.target.value })}
            maxLength={500}
            rows={2}
          />
        </Field>
      </div>

      <Group title={intl.formatMessage(m.ports)} description={intl.formatMessage(m.portsHelp)}>
        <PortRows
          rows={draft.ports}
          badAddress={problems.addresses}
          badFrom={problems.from}
          seen={seen}
          onLeave={leave}
          onChange={(ports) => set({ ports })}
          account={account}
        />
      </Group>

      <Group title={intl.formatMessage(m.volumes)} description={intl.formatMessage(m.volumesHelp)}>
        <VolumeRows
          rows={draft.volumes}
          seen={seen}
          onLeave={leave}
          onChange={(volumes) => set({ volumes })}
          shares={shareChoices}
        />
      </Group>

      <div className="flex flex-col gap-4">
        <VarsField
          label={intl.formatMessage(m.env)}
          description={intl.formatMessage(m.envHelp)}
          value={draft.env}
          onChange={(env) => set({ env })}
          tried={tried}
        />
        <VarsField
          label={intl.formatMessage(m.secretEnv)}
          description={
            keptSecrets.length > 0
              ? intl.formatMessage(m.secretEnvKept, {
                  names: intl.formatList(keptSecrets, { type: "conjunction" }),
                })
              : intl.formatMessage(m.secretEnvHelp)
          }
          value={draft.secretEnv}
          onChange={(secretEnv) => set({ secretEnv })}
          tried={tried}
          secret
        />
        {keptSecrets.length > 0 && draft.secretEnv.trim() === "" ? (
          <CheckField
            checked={dropSecrets}
            onChange={setDropSecrets}
            label={intl.formatMessage(m.secretEnvRemove)}
          />
        ) : null}
      </div>

      <Group title={intl.formatMessage(m.web)}>
        <CheckField
          toggle
          checked={draft.web.enabled}
          onChange={(enabled) => set({ web: { ...draft.web, enabled } })}
          label={intl.formatMessage(m.webEnabled)}
        />
        {draft.web.enabled ? (
          <div className="flex flex-col gap-4 ps-1">
            <Field
              label={intl.formatMessage(m.webPort)}
              error={
                problems.webPort && seen("web.port") ? intl.formatMessage(m.webPortBad) : undefined
              }
            >
              <Input
                value={draft.web.port}
                onChange={(e) => set({ web: { ...draft.web, port: e.target.value } })}
                onBlur={() => leave("web.port")}
                inputMode="numeric"
                className="w-32"
                placeholder="8096"
              />
            </Field>
            <CheckField
              checked={draft.web.publish}
              onChange={(publish) => set({ web: { ...draft.web, publish } })}
              label={intl.formatMessage(m.publish)}
            />
            {draft.web.publish ? (
              <>
                <Field
                  label={intl.formatMessage(m.host)}
                  description={intl.formatMessage(m.hostHelp)}
                >
                  <Input
                    value={draft.web.host}
                    onChange={(e) => set({ web: { ...draft.web, host: e.target.value } })}
                    spellCheck={false}
                    autoComplete="off"
                    translate="no"
                    className="max-w-md"
                    placeholder="media.example.com"
                  />
                </Field>
                <AccessChoice
                  value={draft.web.access}
                  onChange={(access) => set({ web: { ...draft.web, access } })}
                />
              </>
            ) : null}
          </div>
        ) : null}
      </Group>

      <Group title={intl.formatMessage(m.updates)}>
        <ChoiceField
          label={intl.formatMessage(m.policy)}
          value={draft.policy}
          values={policies}
          onChange={(policy) => set({ policy })}
          name={(policy) => intl.formatMessage(m.policyName, { policy })}
        />
        <ChoiceField
          label={intl.formatMessage(m.restart)}
          value={draft.restart === "" ? "default" : draft.restart}
          values={restarts}
          onChange={(v) => set({ restart: v === "default" ? "" : v })}
          name={(v) => intl.formatMessage(m.restartName, { policy: selectKey(v) })}
        />
      </Group>

      {account ? (
        <Alert tone="info">{intl.formatMessage(m.accountOnly)}</Alert>
      ) : (
        <CheckField
          checked={draft.gpu}
          onChange={(gpu) => set({ gpu })}
          label={intl.formatMessage(m.gpu)}
        />
      )}

      <Collapsible>
        <CollapsibleTrigger>{intl.formatMessage(m.more)}</CollapsibleTrigger>
        <CollapsibleContent className="mt-3 flex flex-col gap-4">
          <ChoiceField
            label={intl.formatMessage(m.networkMode)}
            value={draft.networkMode}
            values={account ? modes.filter((x) => x !== "host") : modes}
            onChange={(networkMode) => set({ networkMode })}
            name={(mode) => intl.formatMessage(m.networkModeName, { mode })}
          />
          {draft.networkMode === "network" ? (
            owned.length > 0 && networkKind ? (
              <>
                <ChoiceField
                  label={intl.formatMessage(m.network)}
                  value={draft.network || (owned[0]?.id ?? "")}
                  values={owned.map((n) => n.id)}
                  onChange={(network) => set({ network })}
                  name={(id) => {
                    const n = owned.find((x) => x.id === id);
                    return n ? resourceTitle(networkKind, n) : id;
                  }}
                />
                <Field
                  label={intl.formatMessage(m.ipv4)}
                  description={intl.formatMessage(m.ipv4Help)}
                >
                  <Input
                    value={draft.ipv4}
                    onChange={(e) => set({ ipv4: e.target.value })}
                    spellCheck={false}
                    translate="no"
                    className="max-w-xs font-mono"
                    placeholder="192.168.1.40"
                  />
                </Field>
                <Field
                  label={intl.formatMessage(m.ipv6)}
                  description={intl.formatMessage(m.ipv6Help)}
                >
                  <Input
                    value={draft.ipv6}
                    onChange={(e) => set({ ipv6: e.target.value })}
                    spellCheck={false}
                    translate="no"
                    className="max-w-xs font-mono"
                    placeholder="fd00:1::40"
                  />
                </Field>
              </>
            ) : (
              <p className="text-muted-foreground text-sm">{intl.formatMessage(m.networkNone)}</p>
            )
          ) : null}
          <div className="flex flex-wrap gap-4">
            <Field
              label={intl.formatMessage(m.cpus)}
              description={intl.formatMessage(m.cpusHelp)}
              error={problems.cpus && seen("cpus") ? intl.formatMessage(m.cpusBad) : undefined}
              className="max-w-xs flex-1"
            >
              <Input
                value={draft.cpus}
                onChange={(e) => set({ cpus: e.target.value })}
                onBlur={() => leave("cpus")}
                inputMode="decimal"
                className="w-32"
              />
            </Field>
            <Field
              label={intl.formatMessage(m.memory)}
              description={intl.formatMessage(m.memoryHelp)}
              error={
                problems.memoryMB && seen("memoryMB") ? intl.formatMessage(m.memoryBad) : undefined
              }
              className="max-w-xs flex-1"
            >
              <Input
                value={draft.memoryMB}
                onChange={(e) => set({ memoryMB: e.target.value })}
                onBlur={() => leave("memoryMB")}
                inputMode="numeric"
                className="w-32"
              />
            </Field>
          </div>
          <ChoiceField
            label={intl.formatMessage(m.healthCheck)}
            value={draft.health.mode}
            values={healthModes}
            onChange={(mode) => set({ health: { ...draft.health, mode } })}
            name={(mode) => intl.formatMessage(m.healthName, { mode })}
          />
          {draft.health.mode === "shell" ? (
            <div className="flex flex-col gap-4 ps-1">
              <Field
                label={intl.formatMessage(m.healthShell)}
                description={intl.formatMessage(m.healthShellHelp)}
                error={
                  tried && problems.health === "missing"
                    ? intl.formatMessage(m.healthShellMissing)
                    : undefined
                }
              >
                <Input
                  value={draft.health.shell}
                  onChange={(e) => set({ health: { ...draft.health, shell: e.target.value } })}
                  spellCheck={false}
                  translate="no"
                  className="font-mono"
                  placeholder="curl -f http://localhost:8096/health"
                />
              </Field>
              <Field
                label={intl.formatMessage(m.healthInterval)}
                description={intl.formatMessage(m.healthIntervalHelp)}
                error={
                  problems.health === "interval" && seen("health.interval")
                    ? intl.formatMessage(m.healthIntervalBad)
                    : undefined
                }
              >
                <Input
                  value={draft.health.interval}
                  onChange={(e) => set({ health: { ...draft.health, interval: e.target.value } })}
                  onBlur={() => leave("health.interval")}
                  inputMode="numeric"
                  className="w-32"
                  placeholder="30"
                />
              </Field>
            </div>
          ) : null}
          <RegistryFields
            value={draft.registry}
            onChange={(registry) => set({ registry })}
            kept={Boolean(
              was?.registry?.password && was.registry.server === draft.registry.server.trim(),
            )}
            bad={tried && Boolean(problems.registry)}
          />
          <Group
            title={intl.formatMessage(m.database)}
            description={intl.formatMessage(m.databaseHelp)}
          >
            {databasesOn || draft.database.family !== "" ? (
              <ChoiceField
                label={intl.formatMessage(m.databaseEngine)}
                value={draft.database.family}
                values={databaseChoices}
                onChange={(family) => set({ database: { ...draft.database, family } })}
                name={(family) =>
                  intl.formatMessage(m.databaseFamily, { family: family || "none" })
                }
              />
            ) : (
              <p className="text-muted-foreground text-sm">{intl.formatMessage(m.databaseOff)}</p>
            )}
            {draft.database.family !== "" ? (
              <>
                <Field
                  label={intl.formatMessage(m.databaseName)}
                  description={intl.formatMessage(m.databaseNameHelp)}
                  error={
                    tried && problems.database === "name"
                      ? intl.formatMessage(m.databaseNameBad)
                      : undefined
                  }
                >
                  <Input
                    value={draft.database.name}
                    onChange={(e) => set({ database: { ...draft.database, name: e.target.value } })}
                    spellCheck={false}
                    translate="no"
                    className="max-w-xs font-mono"
                    placeholder="nextcloud"
                  />
                </Field>
                <Field
                  label={intl.formatMessage(m.databaseEnv)}
                  description={intl.formatMessage(m.databaseEnvHelp)}
                  error={
                    problems.databaseEnv.length > 0 && seen("database.env")
                      ? intl.formatMessage(m.databaseEnvBad, {
                          count: problems.databaseEnv.length,
                          lines: intl.formatList(problems.databaseEnv.map(String), {
                            type: "conjunction",
                          }),
                        })
                      : undefined
                  }
                >
                  <Textarea
                    value={draft.database.env}
                    onChange={(e) => set({ database: { ...draft.database, env: e.target.value } })}
                    onBlur={() => leave("database.env")}
                    spellCheck={false}
                    autoComplete="off"
                    translate="no"
                    className="font-mono"
                    rows={3}
                    placeholder={"NEXTCLOUD_DB_HOST=host\nNEXTCLOUD_DB_PASSWORD=password"}
                  />
                </Field>
              </>
            ) : null}
          </Group>
          {account ? null : (
            <>
              <Field
                label={intl.formatMessage(m.devices)}
                description={intl.formatMessage(m.devicesHelp)}
              >
                <Textarea
                  value={draft.devices}
                  onChange={(e) => set({ devices: e.target.value })}
                  spellCheck={false}
                  translate="no"
                  className="font-mono"
                  rows={2}
                />
              </Field>
              <CheckField
                checked={draft.privileged}
                onChange={(privileged) => set({ privileged })}
                label={intl.formatMessage(m.privileged)}
              />
              <CheckField
                checked={draft.dockerSocket}
                onChange={(dockerSocket) => set({ dockerSocket })}
                label={intl.formatMessage(m.dockerSocket)}
              />
            </>
          )}
        </CollapsibleContent>
      </Collapsible>

      <RiskWarnings
        needed={needed}
        accepted={draft.accepted}
        onChange={(accepted) => set({ accepted })}
      />
      {tried && problems.risks.length > 0 ? (
        <p className="text-danger text-sm" role="alert">
          {intl.formatMessage(m.riskNeeded)}
        </p>
      ) : null}

      <div className="flex flex-wrap gap-2">
        <Button type="submit" disabled={flow.state.step === "previewing"}>
          {intl.formatMessage(m.review)}
        </Button>
        <Button type="button" variant="outline" onClick={onCancel}>
          {intl.formatMessage(m.cancel)}
        </Button>
      </div>
      <ReviewDialog
        open={open}
        onOpenChange={setOpen}
        title={intl.formatMessage(editing ? m.reviewAppChange : m.reviewApp, { name: draft.name })}
        flow={flow}
      />
    </Form>
  );
}
