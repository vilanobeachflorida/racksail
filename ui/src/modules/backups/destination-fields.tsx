import { ScanSearch } from "lucide-react";
import { useState } from "react";
import { type IntlShape, useIntl } from "react-intl";
import { resourceTitle } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { RadioGroup, RadioGroupItem } from "@/design/components/ui/choice";
import { Alert } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Input, Textarea } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { ErrorState } from "@/design/components/ui/states";
import { ApiError, type Problem } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { errorMessage, errorMessageId } from "@/lib/errors";
import {
  type DestinationSpec,
  type DestinationType,
  type HostKey,
  list,
  scanHostKeys,
  useKind,
  useProviders,
} from "./api";
import { m } from "./ids";
import { typeMessages } from "./parts";

// The choice of a local repository that isn't on a storage pool.
const noPool = "none";

/** The destination types built in; an add-on's are offered when one provides destinations. */
export const destinationTypes = ["local", "s3", "sftp", "rest", "b2"] as const;

/** A destination being described: its settings and the values of its secret fields. */
export interface DestinationDraft {
  type: DestinationType;
  /** The type's own settings, by field. */
  fields: Record<string, string>;
  /** Values of the fields that hold secrets, by their path, such as s3.secretAccessKey. */
  secrets: Record<string, string>;
}

export const emptyDraft: DestinationDraft = { type: "local", fields: {}, secrets: {} };

/** The paths of each type's secret fields. */
const secretFields: Partial<Record<DestinationType, string>> = {
  s3: "secretAccessKey",
  sftp: "privateKey",
  rest: "password",
  b2: "accountKey",
  provider: "secret",
};

/**
 * An add-on's settings as a person wrote them: nothing written is none,
 * and anything but a JSON object is null.
 */
export function providerSettings(text: string): Record<string, unknown> | null {
  if (text.trim() === "") {
    return {};
  }
  try {
    const value: unknown = JSON.parse(text);
    return value !== null && typeof value === "object" && !Array.isArray(value)
      ? (value as Record<string, unknown>)
      : null;
  } catch {
    return null;
  }
}

/** What keeps a draft from being sent, as a message id, or null when nothing does. */
export function draftProblem(
  draft: DestinationDraft,
): "backups.dest.chooseProvider" | "backups.dest.badSettings" | null {
  if (draft.type !== "provider") {
    return null;
  }
  if ((draft.fields.provider ?? "") === "") {
    return "backups.dest.chooseProvider";
  }
  return providerSettings(draft.fields.settings ?? "") === null ? "backups.dest.badSettings" : null;
}

/** The secret field of a type, as the change's secrets name it. */
export function secretPath(type: DestinationType): string | undefined {
  const field = secretFields[type];
  return field ? `${type}.${field}` : undefined;
}

/** The spec of a destination a draft describes, its secret fields left out. */
export function draftSpec(name: string, draft: DestinationDraft): DestinationSpec {
  const f = draft.fields;
  const text = (k: string) => (f[k] ?? "").trim();
  const opt = (k: string) => (text(k) ? { [k]: text(k) } : {});
  const spec: DestinationSpec = { name, type: draft.type };
  switch (draft.type) {
    case "local": {
      const quota = Number.parseFloat(text("quotaGiB"));
      spec.local = {
        ...(text("pool") ? { pool: text("pool") } : {}),
        ...(text("pool") && quota > 0 ? { quotaBytes: Math.round(quota * 1024 ** 3) } : {}),
        ...(text("pool") ? {} : opt("path")),
      };
      break;
    }
    case "s3":
      spec.s3 = {
        endpoint: text("endpoint"),
        bucket: text("bucket"),
        accessKeyId: text("accessKeyId"),
        ...opt("prefix"),
        ...opt("region"),
      };
      break;
    case "sftp": {
      const port = Number.parseInt(text("port"), 10);
      spec.sftp = {
        host: text("host"),
        user: text("user"),
        path: text("path"),
        hostKey: text("hostKey"),
        ...(port > 0 ? { port } : {}),
      };
      break;
    }
    case "rest":
      spec.rest = { url: text("url"), ...opt("username") };
      break;
    case "b2":
      spec.b2 = { bucket: text("bucket"), accountId: text("accountId"), ...opt("prefix") };
      break;
    case "provider": {
      const settings = providerSettings(f.settings ?? "") ?? {};
      spec.provider = {
        name: text("provider"),
        ...(Object.keys(settings).length > 0 ? { settings } : {}),
      };
      break;
    }
  }
  return spec;
}

/** The values of a draft's secret fields, by their paths, leaving out those not given. */
export function draftSecrets(draft: DestinationDraft): Record<string, string> {
  const path = secretPath(draft.type);
  const value = path ? (draft.secrets[path] ?? "") : "";
  return path && value.trim() !== "" ? { [path]: value } : {};
}

type FieldProblem = NonNullable<Problem["errors"]>[number];

/** A field's problem in the reader's language: its code's words, or the server's English. */
function problemText(intl: IntlShape, p: FieldProblem): string {
  const id = errorMessageId(p.code);
  if (!Object.hasOwn(intl.messages, id)) {
    return p.message;
  }
  const values: Record<string, string> = {};
  for (const [k, v] of Object.entries(p.params ?? {})) {
    values[k] = typeof v === "string" ? v : JSON.stringify(v);
  }
  return intl.formatMessage({ id }, values);
}

/**
 * What the panel found wrong with a new destination's fields, by their
 * paths in the spec or the secrets, such as name, sftp.host or
 * sftp.privateKey. Problems elsewhere are left to what the error says.
 */
export function destinationProblems(intl: IntlShape, error: unknown): Record<string, string> {
  const fields: Record<string, string> = {};
  if (!(error instanceof ApiError)) {
    return fields;
  }
  for (const p of error.problem.errors ?? []) {
    const location = (p.location ?? "").replace(/^body\./, "");
    const path = location.replace(/^(?:spec|secrets)\./, "");
    if (path !== location) {
      fields[path] ??= problemText(intl, p);
    }
  }
  return fields;
}

/** The path a problem with one of a type's fields names. */
function problemPath(type: DestinationType, field: string): string {
  if (type === "local" && field === "quotaGiB") {
    return "local.quotaBytes";
  }
  if (type === "provider" && field === "provider") {
    return "provider.name";
  }
  return `${type}.${field}`;
}

/**
 * The problems still worth showing once a draft changes: those of the
 * fields that changed go, and all of the type's once the type or the pool
 * does, since the fields shown then change. Problems of fields outside the
 * draft, such as the name, stay for their own fields to clear.
 */
export function problemsAfter(
  problems: Readonly<Record<string, string>>,
  before: DestinationDraft,
  after: DestinationDraft,
): Record<string, string> {
  const own = (path: string) =>
    path === "type" || path === before.type || path.startsWith(`${before.type}.`);
  const reset =
    before.type !== after.type || (before.fields.pool ?? "") !== (after.fields.pool ?? "");
  const changed = new Set<string>();
  for (const k of new Set([...Object.keys(before.fields), ...Object.keys(after.fields)])) {
    if ((before.fields[k] ?? "") !== (after.fields[k] ?? "")) {
      changed.add(problemPath(before.type, k));
    }
  }
  for (const k of new Set([...Object.keys(before.secrets), ...Object.keys(after.secrets)])) {
    if ((before.secrets[k] ?? "") !== (after.secrets[k] ?? "")) {
      changed.add(k);
    }
  }
  return Object.fromEntries(
    Object.entries(problems).filter(([path]) => !own(path) || (!reset && !changed.has(path))),
  );
}

/** Reads an SFTP server's keys for a person to check and pin one. */
function HostKeyField({
  host,
  port,
  value,
  problem,
  onChange,
}: {
  host: string;
  port: string;
  value: string;
  /** What the panel found wrong with the key. */
  problem?: string | undefined;
  onChange: (key: string) => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const [keys, setKeys] = useState<HostKey[] | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const scan = async () => {
    setBusy(true);
    setError(null);
    try {
      const found = await scanHostKeys(api, host.trim(), Number.parseInt(port, 10) || undefined);
      setKeys(list(found.keys));
    } catch (e) {
      setError(errorMessage(intl, e));
    } finally {
      setBusy(false);
    }
  };
  return (
    <div className="flex flex-col gap-2">
      <Field
        label={intl.formatMessage(m("backups.dest.hostKey"))}
        description={intl.formatMessage(m("backups.dest.hostKeyHelp"))}
        error={problem}
      >
        <Textarea
          rows={2}
          className="font-mono text-xs"
          value={value}
          required
          placeholder="ssh-ed25519 AAAA..."
          translate="no"
          onChange={(e) => onChange(e.target.value)}
        />
      </Field>
      <div>
        <Button
          type="button"
          variant="outline"
          size="sm"
          busy={busy}
          disabled={host.trim() === ""}
          onClick={scan}
        >
          <ScanSearch aria-hidden="true" />
          {intl.formatMessage(m("backups.dest.scan"))}
        </Button>
      </div>
      {error ? <Alert tone="danger">{error}</Alert> : null}
      {keys && keys.length > 0 ? (
        <RadioGroup
          value={value}
          onValueChange={onChange}
          aria-label={intl.formatMessage(m("backups.dest.hostKey"))}
        >
          {keys.map((k) => (
            <div key={k.key} className="flex items-start gap-3 rounded-md border border-border p-3">
              <RadioGroupItem id={`hostkey-${k.fingerprint}`} value={k.key} />
              <Label
                htmlFor={`hostkey-${k.fingerprint}`}
                className="flex flex-col items-start gap-0.5"
              >
                <span>{k.type}</span>
                <span className="break-all font-mono font-normal text-xs">{k.fingerprint}</span>
              </Label>
            </div>
          ))}
          <p className="text-muted-foreground text-xs">
            {intl.formatMessage(m("backups.dest.compare"))}
          </p>
        </RadioGroup>
      ) : null}
    </div>
  );
}

/** The fields of a destination of a type, and its secret's. */
export function DestinationFields({
  draft,
  onChange,
  pools = true,
  problems,
}: {
  draft: DestinationDraft;
  onChange: (draft: DestinationDraft) => void;
  /** Whether a local destination may go on a storage pool, which only a new one may. */
  pools?: boolean;
  /**
   * What the panel found wrong, by the paths destinationProblems gives:
   * each shows under its field, and those of no field shown above them.
   */
  problems?: Readonly<Record<string, string>>;
}) {
  const intl = useIntl();
  // The problems the fields shown take, so the rest still show somewhere.
  const placed = new Set<string>();
  const problemAt = (path: string) => {
    placed.add(path);
    return problems?.[path];
  };
  const poolKind = useKind("storage.pool").kind;
  const poolList = useResourceList(pools ? poolKind : undefined);
  const providerList = useProviders();
  const providers = list(providerList.data?.providers);
  const types: DestinationType[] = [
    ...destinationTypes,
    ...(providers.length > 0 ? ["provider" as const] : []),
  ];
  const f = draft.fields;
  const chosen = providers.find((p) => p.name === f.provider);
  const badSettings = providerSettings(f.settings ?? "") === null;
  const set = (k: string, v: string) => onChange({ ...draft, fields: { ...f, [k]: v } });
  const secret = secretPath(draft.type);
  const setSecret = (v: string) =>
    secret ? onChange({ ...draft, secrets: { ...draft.secrets, [secret]: v } }) : undefined;
  const input = (
    k: string,
    label: Parameters<typeof m>[0],
    options: {
      help?: Parameters<typeof m>[0];
      placeholder?: string;
      required?: boolean;
      mono?: boolean;
      type?: string;
    } = {},
  ) => (
    <Field
      key={k}
      label={intl.formatMessage(m(label))}
      {...(options.help ? { description: intl.formatMessage(m(options.help)) } : {})}
      error={problemAt(problemPath(draft.type, k))}
    >
      <Input
        value={f[k] ?? ""}
        type={options.type ?? "text"}
        required={options.required ?? false}
        // The examples are addresses, paths and names, the same in every language.
        {...(options.placeholder
          ? { placeholder: options.placeholder, translate: "no" as const }
          : {})}
        {...(options.mono ? { className: "font-mono", translate: "no" as const } : {})}
        onChange={(e) => set(k, e.target.value)}
      />
    </Field>
  );
  const secretInput = (
    label: Parameters<typeof m>[0],
    help?: Parameters<typeof m>[0],
    area = false,
  ) => (
    <Field
      label={intl.formatMessage(m(label))}
      {...(help ? { description: intl.formatMessage(m(help)) } : {})}
      error={secret ? problemAt(secret) : undefined}
    >
      {area ? (
        <Textarea
          rows={4}
          className="font-mono text-xs"
          value={secret ? (draft.secrets[secret] ?? "") : ""}
          onChange={(e) => setSecret(e.target.value)}
          autoComplete="off"
          spellCheck={false}
        />
      ) : (
        <Input
          type="password"
          autoComplete="new-password"
          value={secret ? (draft.secrets[secret] ?? "") : ""}
          onChange={(e) => setSecret(e.target.value)}
        />
      )}
    </Field>
  );
  const poolItems = list(poolList.data?.items).filter((p) => !p.deletedAt);
  const settingsProblem = draft.type === "provider" ? problemAt("provider.settings") : undefined;
  // The chosen type's fields come first, so what they leave of the
  // problems is known before the rest renders.
  const fields = (
    <>
      {draft.type === "local" ? (
        <>
          {pools && poolList.isError ? (
            <ErrorState
              title={intl.formatMessage(m("backups.dest.poolsFailed"))}
              error={poolList.error}
              onRetry={() => void poolList.refetch()}
            />
          ) : null}
          {pools && poolItems.length > 0 ? (
            <Field
              label={intl.formatMessage(m("backups.dest.pool"))}
              description={intl.formatMessage(m("backups.dest.poolHelp"))}
              error={problemAt("local.pool")}
            >
              <Select
                value={f.pool || noPool}
                onValueChange={(v) => set("pool", v === noPool ? "" : v)}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value={noPool}>
                    {intl.formatMessage(m("backups.dest.noPool"))}
                  </SelectItem>
                  {poolItems.map((p) => (
                    <SelectItem key={p.id} value={p.id}>
                      {resourceTitle(poolKind, p)}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </Field>
          ) : null}
          {f.pool
            ? input("quotaGiB", "backups.dest.quota", {
                help: "backups.dest.quotaHelp",
                type: "number",
              })
            : input("path", "backups.dest.path", {
                help: "backups.dest.pathHelp",
                placeholder: "/mnt/racksail/usb1/backups",
                mono: true,
              })}
        </>
      ) : null}
      {draft.type === "s3" ? (
        <>
          {input("endpoint", "backups.dest.endpoint", {
            help: "backups.dest.endpointHelp",
            placeholder: "s3.amazonaws.com",
            required: true,
            mono: true,
          })}
          <div className="grid gap-4 sm:grid-cols-2">
            {input("bucket", "backups.dest.bucket", { required: true, mono: true })}
            {input("prefix", "backups.dest.prefix", { placeholder: "racksail/web1", mono: true })}
          </div>
          {input("region", "backups.dest.region", { placeholder: "eu-central-1", mono: true })}
          <div className="grid gap-4 sm:grid-cols-2">
            {input("accessKeyId", "backups.dest.accessKeyId", { required: true, mono: true })}
            {secretInput("backups.dest.secretAccessKey")}
          </div>
        </>
      ) : null}
      {draft.type === "sftp" ? (
        <>
          <div className="grid gap-4 sm:grid-cols-[1fr_8rem]">
            {input("host", "backups.dest.host", {
              placeholder: "backup.example.com",
              required: true,
              mono: true,
            })}
            {input("port", "backups.dest.port", { placeholder: "22", type: "number" })}
          </div>
          <div className="grid gap-4 sm:grid-cols-2">
            {input("user", "backups.dest.user", { required: true, mono: true })}
            {input("path", "backups.dest.remotePath", {
              placeholder: "/backups/web1",
              required: true,
              mono: true,
            })}
          </div>
          <HostKeyField
            host={f.host ?? ""}
            port={f.port ?? ""}
            value={f.hostKey ?? ""}
            problem={problemAt("sftp.hostKey")}
            onChange={(v) => set("hostKey", v)}
          />
          {secretInput("backups.dest.privateKey", "backups.dest.privateKeyHelp", true)}
        </>
      ) : null}
      {draft.type === "rest" ? (
        <>
          {input("url", "backups.dest.url", {
            help: "backups.dest.urlHelp",
            placeholder: "https://backup.example.com:8000/web1",
            required: true,
            mono: true,
          })}
          <div className="grid gap-4 sm:grid-cols-2">
            {input("username", "backups.dest.username", { mono: true })}
            {secretInput("backups.dest.password")}
          </div>
        </>
      ) : null}
      {draft.type === "b2" ? (
        <>
          <div className="grid gap-4 sm:grid-cols-2">
            {input("bucket", "backups.dest.bucket", { required: true, mono: true })}
            {input("prefix", "backups.dest.prefix", { placeholder: "web1", mono: true })}
          </div>
          <div className="grid gap-4 sm:grid-cols-2">
            {input("accountId", "backups.dest.accountId", { required: true, mono: true })}
            {secretInput("backups.dest.accountKey")}
          </div>
        </>
      ) : null}
      {draft.type === "provider" ? (
        <>
          <Field
            label={intl.formatMessage(m("backups.dest.provider"))}
            description={chosen?.description ?? intl.formatMessage(m("backups.dest.providerHelp"))}
            error={problemAt("provider.name")}
            check={f.provider ? undefined : intl.formatMessage(m("backups.dest.chooseProvider"))}
          >
            <Select value={f.provider ?? ""} onValueChange={(v) => set("provider", v)}>
              <SelectTrigger>
                <SelectValue placeholder={intl.formatMessage(m("backups.dest.chooseProvider"))} />
              </SelectTrigger>
              <SelectContent>
                {providers.map((p) => (
                  <SelectItem key={p.name} value={p.name}>
                    {p.title}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </Field>
          <Field
            label={intl.formatMessage(m("backups.dest.settings"))}
            description={intl.formatMessage(m("backups.dest.settingsHelp"))}
            error={
              badSettings ? intl.formatMessage(m("backups.dest.badSettings")) : settingsProblem
            }
            // Shown as it's typed, and holds the form back meanwhile.
            check={badSettings ? intl.formatMessage(m("backups.dest.badSettings")) : undefined}
          >
            <Textarea
              rows={4}
              className="font-mono text-xs"
              value={f.settings ?? ""}
              placeholder='{"folder": "web1"}'
              spellCheck={false}
              onChange={(e) => set("settings", e.target.value)}
            />
          </Field>
          {secretInput("backups.dest.providerSecret", "backups.dest.providerSecretHelp")}
        </>
      ) : null}
    </>
  );
  const unplaced = Object.entries(problems ?? {}).filter(([path]) => !placed.has(path));
  return (
    <div className="flex flex-col gap-4">
      <RadioGroup
        value={draft.type}
        onValueChange={(v) => onChange({ type: v as DestinationType, fields: {}, secrets: {} })}
        aria-label={intl.formatMessage(m("backups.dest.type"))}
        className="sm:grid-cols-2"
      >
        {types.map((t) => (
          <div key={t} className="flex items-start gap-3 rounded-md border border-border p-3">
            <RadioGroupItem id={`dest-type-${t}`} value={t} />
            <Label htmlFor={`dest-type-${t}`} className="flex flex-col items-start gap-0.5">
              <span>{intl.formatMessage(typeMessages[t])}</span>
              <span className="font-normal text-muted-foreground text-xs">
                {intl.formatMessage(m(`backups.dest.typeHelp.${t}`))}
              </span>
            </Label>
          </div>
        ))}
      </RadioGroup>
      {providerList.isError ? (
        <ErrorState
          title={intl.formatMessage(m("backups.dest.providersFailed"))}
          error={providerList.error}
          onRetry={() => void providerList.refetch()}
        />
      ) : null}
      {unplaced.length > 0 ? (
        <Alert tone="danger">
          <ul className="flex flex-col gap-1">
            {unplaced.map(([path, text]) => (
              <li key={path}>{text}</li>
            ))}
          </ul>
        </Alert>
      ) : null}
      {fields}
    </div>
  );
}
