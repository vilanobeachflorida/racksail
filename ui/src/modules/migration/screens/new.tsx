import { useNavigate } from "@tanstack/react-router";
import { BookOpen, KeyRound, Plus, Trash2 } from "lucide-react";
import { type FormEvent, useId, useState } from "react";
import { useIntl } from "react-intl";
import { createResource } from "@/app/screens/resources/api";
import type { Kind } from "@/app/screens/resources/kinds";
import { docsURL } from "@/app/topbar";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Checkbox, RadioGroup, RadioGroupItem } from "@/design/components/ui/choice";
import { Alert } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input, Textarea } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
import { ErrorState } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import {
  type HostKey,
  list,
  lookUpHostKeys,
  type MigrationSettings,
  type MigrationSpec,
  migrationPath,
  type Reach,
  reachesOf,
  type SourceField,
  type SourceInfo,
  useSources,
  whereFrom,
} from "../api";
import { useChange } from "../change";
import { m } from "../m";
import { MigrationScreen, useSourceText } from "../shared";
import { archiveName, archiveTypes, isArchive, keepArchive } from "../upload";

const reachWords = {
  ssh: { title: m("migration.reach.ssh.title"), description: m("migration.reach.ssh.description") },
  upload: {
    title: m("migration.reach.upload.title"),
    description: m("migration.reach.upload.description"),
  },
  download: {
    title: m("migration.reach.download.title"),
    description: m("migration.reach.download.description"),
  },
  api: { title: m("migration.reach.api.title"), description: m("migration.reach.api.description") },
  mounted: {
    title: m("migration.reach.mounted.title"),
    description: m("migration.reach.mounted.description"),
  },
  addon: {
    title: m("migration.reach.addon.title"),
    description: m("migration.reach.addon.description"),
  },
} as const;

const sha256 = /^[0-9a-f]{64}$/;

/** Whether text is an address the migration fetches from or asks: https, with no user or fragment. */
function isHTTPS(raw: string): boolean {
  try {
    const u = new URL(raw);
    return u.protocol === "https:" && u.host !== "" && !u.username && !u.password && !u.hash;
  } catch {
    return false;
  }
}

/** Whether a path is a clean directory below where disks and shares are mounted. */
function isMounted(p: string): boolean {
  const parts = p.split("/");
  return (
    /^\/(mnt|media)\/./.test(p) &&
    parts.slice(1).every((part) => part !== "" && part !== "." && part !== "..")
  );
}

/** What an archive fetched over HTTPS or an API takes: where it is and how it signs in. */
interface HTTPS {
  url: string;
  token: string;
  header: string;
  prefix: string;
  certSha256: string;
  sha256: string;
}

const noHTTPS: HTTPS = { url: "", token: "", header: "", prefix: "", certSha256: "", sha256: "" };

/** Whether a source's field applies to the reach chosen. */
const appliesTo = (f: SourceField, reach: Reach) => !f.reaches?.length || f.reaches.includes(reach);

/**
 * The names of the options kept as secrets whatever the source, and the
 * only secret options an add-on's importer has, since the panel doesn't
 * know its fields; a built-in source marks its own secret fields.
 */
const secretOptions = ["password", "passphrase", "key", "token", "secret"];

/** What a setting of an add-on's importer may be called. */
const optionName = /^[a-z][A-Za-z0-9]{0,31}$/;

/** A setting of an add-on's importer, as the form has it. */
interface AddonOption {
  id: number;
  name: string;
  value: string;
}

function NewMigration({ kind }: { kind: Kind }) {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const change = useChange();
  const sources = useSources();
  const sourceText = useSourceText();
  const ids = useId();
  const all = list(sources.data?.sources);
  const [source, setSource] = useState("cwp");
  const chosen = all.find((s) => s.name === source) ?? all[0];
  const reaches = reachesOf(chosen);
  const words = useSourceWords();
  const [picked, setPicked] = useState<Reach | null>(null);
  const reach: Reach = picked && reaches.includes(picked) ? picked : (reaches[0] ?? "ssh");
  // An add-on's importer reaches its server itself, with the SSH settings
  // the migration keeps for it when it reads the server over SSH.
  const [addonSSH, setAddonSSH] = useState(true);
  const [addonOptions, setAddonOptions] = useState<AddonOption[]>([]);
  const overSSH = reach === "ssh" || (reach === "addon" && addonSSH);
  const fields = list(chosen?.fields).filter((f) => appliesTo(f, reach));
  const [name, setName] = useState("");
  const [host, setHost] = useState("");
  const [port, setPort] = useState("");
  const [user, setUser] = useState("root");
  const [auth, setAuth] = useState<"password" | "key">("password");
  const [secret, setSecret] = useState("");
  const [keys, setKeys] = useState<HostKey[] | null>(null);
  const [fingerprint, setFingerprint] = useState("");
  const [confirmed, setConfirmed] = useState(false);
  const [looking, setLooking] = useState(false);
  const [problem, setProblem] = useState<string | null>(null);
  const [archive, setArchive] = useState<File | null>(null);
  const [archiveSum, setArchiveSum] = useState("");
  const [https, setHTTPS] = useState<HTTPS>(noHTTPS);
  const [path, setPath] = useState("");
  const [options, setOptions] = useState<Record<string, string>>({});

  const portNumber = Number.parseInt(port, 10) || 0;
  const lookUp = async () => {
    setLooking(true);
    setProblem(null);
    setKeys(null);
    setFingerprint("");
    setConfirmed(false);
    try {
      const found = await lookUpHostKeys(api, host.trim(), portNumber);
      setKeys(found.keys ?? []);
      setFingerprint(found.keys?.[0]?.fingerprint ?? "");
    } catch (error) {
      setProblem(errorMessage(intl, error));
    } finally {
      setLooking(false);
    }
  };

  const sum = archiveSum.trim().toLowerCase();
  const httpsSum = https.sha256.trim().toLowerCase();
  const cert = https.certSha256.trim().toLowerCase().replaceAll(":", "");
  const url = https.url.trim();
  const dir = path.trim();
  const bad = {
    archive: archive !== null && !isArchive(archive),
    archiveSum: sum !== "" && !sha256.test(sum),
    url: url !== "" && !isHTTPS(url),
    cert: cert !== "" && !sha256.test(cert),
    httpsSum: httpsSum !== "" && !sha256.test(httpsSum),
    path: dir !== "" && !isMounted(dir),
  };

  /** The settings and secrets of what the form says. */
  const settingsOf = (): { settings: MigrationSettings; secrets: Record<string, string> } => {
    const settings: MigrationSettings = reach === "addon" ? {} : { reach };
    const secrets: Record<string, string> = {};
    if (overSSH) {
      settings.ssh = {
        host: host.trim(),
        user: user.trim() || "root",
        hostKey: fingerprint,
        ...(portNumber > 0 ? { port: portNumber } : {}),
      };
      secrets[auth === "key" ? "settings.ssh.key" : "settings.ssh.password"] = secret;
    } else if (reach === "upload" && archive) {
      settings.upload = {
        name: archiveName(archive.name) ?? archive.name,
        sizeBytes: archive.size,
        ...(sum ? { sha256: sum } : {}),
      };
    } else if (reach === "download" || reach === "api") {
      const block = {
        url,
        ...(https.header.trim() ? { header: https.header.trim() } : {}),
        ...(https.prefix ? { prefix: https.prefix } : {}),
        ...(cert ? { certSha256: cert } : {}),
      };
      if (reach === "download") {
        settings.download = { ...block, ...(httpsSum ? { sha256: httpsSum } : {}) };
      } else {
        settings.api = block;
      }
      if (https.token) {
        secrets[`settings.${reach}.token`] = https.token;
      }
    } else if (reach === "mounted") {
      settings.mounted = { path: dir };
    }
    const given: Record<string, string> = {};
    for (const f of fields) {
      const value = f.multiline ? (options[f.name] ?? "") : (options[f.name] ?? "").trim();
      if (value === "") {
        continue;
      }
      if (f.secret) {
        secrets[`settings.options.${f.name}`] = value;
      } else {
        given[f.name] = value;
      }
    }
    if (reach === "addon") {
      for (const o of addonOptions) {
        const optName = o.name.trim();
        if (optName === "" || o.value === "") {
          continue;
        }
        if (secretOptions.includes(optName)) {
          secrets[`settings.options.${optName}`] = o.value;
        } else {
          given[optName] = o.value;
        }
      }
    }
    if (Object.keys(given).length > 0) {
      settings.options = given;
    }
    return { settings, secrets };
  };
  const optionProblems = addonOptionProblems(addonOptions);

  const submit = (event: FormEvent) => {
    event.preventDefault();
    const { settings, secrets } = settingsOf();
    const source = chosen?.name ?? "";
    const title =
      name.trim() ||
      intl.formatMessage(m("migration.detail.from"), { host: whereFrom({ settings, source }) });
    const spec: MigrationSpec = { name: title, source, settings };
    // The archive goes up from the migration's screen once it is made.
    const file = reach === "upload" ? archive : null;
    change.start(
      {
        title: intl.formatMessage(m("migration.new.change"), { name: title }),
        secrets: true,
        onApplied: (cs) => {
          const id = cs.changes?.[0]?.id;
          if (id) {
            if (file) {
              keepArchive(id, file);
            }
            void navigate({ to: migrationPath(id) });
          }
        },
      },
      (options) =>
        createResource(
          api,
          kind,
          {
            spec,
            scope: { level: "server" },
            ...(Object.keys(secrets).length > 0 ? { secrets } : {}),
          },
          options,
        ),
    );
  };

  const reachReady = {
    ssh: host.trim() !== "" && secret !== "" && fingerprint !== "" && confirmed,
    upload: archive !== null && !bad.archive && !bad.archiveSum,
    download: url !== "" && !bad.url && !bad.cert && !bad.httpsSum,
    api: url !== "" && !bad.url && !bad.cert && https.token !== "",
    mounted: dir !== "" && !bad.path,
  };
  const ready =
    chosen !== undefined &&
    (overSSH
      ? reachReady.ssh
      : reach === "addon" || reachReady[reach as Exclude<Reach, "ssh" | "addon">]) &&
    (reach !== "addon" || optionProblems.size === 0) &&
    fields.every((f) => !f.required || (options[f.name] ?? "").trim() !== "");
  return (
    <div className="mx-auto flex max-w-3xl flex-col gap-6">
      <header className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{intl.formatMessage(m("migration.new.title"))}</h1>
        <p className="max-w-prose text-muted-foreground">
          {intl.formatMessage(m("migration.new.description"))}
        </p>
      </header>
      <Form className="flex flex-col gap-6" onSubmit={submit}>
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("migration.new.source"))}</CardTitle>
          </CardHeader>
          <CardContent>
            {sources.isError ? (
              <ErrorState
                title={intl.formatMessage(m("migration.new.sourcesFailed"))}
                error={sources.error}
                onRetry={() => void sources.refetch()}
              />
            ) : sources.isPending ? (
              <Skeleton className="h-24 w-full" />
            ) : null}
            <RadioGroup
              value={chosen?.name ?? source}
              onValueChange={setSource}
              aria-label={intl.formatMessage(m("migration.new.source"))}
            >
              {all.map((s) => {
                const text = sourceText(s);
                return (
                  <div key={s.name} className="flex items-start gap-3">
                    <RadioGroupItem value={s.name} id={`${ids}-${s.name}`} className="mt-1" />
                    <Label
                      htmlFor={`${ids}-${s.name}`}
                      className="flex flex-col items-start gap-0.5"
                    >
                      <span className="font-medium">{text.title}</span>
                      <span className="font-normal text-muted-foreground text-sm">
                        {text.description}
                      </span>
                    </Label>
                  </div>
                );
              })}
            </RadioGroup>
            {chosen && !chosen.owner ? (
              <Button asChild variant="outline" size="sm" className="mt-4">
                <a href={`${docsURL}migration/${chosen.name}/`} target="_blank" rel="noreferrer">
                  <BookOpen aria-hidden="true" />
                  {intl.formatMessage(m("migration.new.guide"), {
                    source: sourceText(chosen).title,
                  })}
                </a>
              </Button>
            ) : null}
          </CardContent>
        </Card>
        {reaches.length > 1 ? (
          <Card>
            <CardHeader>
              <CardTitle>{intl.formatMessage(m("migration.new.reach"))}</CardTitle>
            </CardHeader>
            <CardContent>
              <RadioGroup
                value={reach}
                onValueChange={(v) => setPicked(v as Reach)}
                aria-label={intl.formatMessage(m("migration.new.reach"))}
              >
                {reaches.map((r) => (
                  <div key={r} className="flex items-start gap-3">
                    <RadioGroupItem value={r} id={`${ids}-reach-${r}`} className="mt-1" />
                    <Label
                      htmlFor={`${ids}-reach-${r}`}
                      className="flex flex-col items-start gap-0.5"
                    >
                      <span className="font-medium">
                        {words(chosen, `reach.${r}.title`, intl.formatMessage(reachWords[r].title))}
                      </span>
                      <span className="font-normal text-muted-foreground text-sm">
                        {words(
                          chosen,
                          `reach.${r}.description`,
                          intl.formatMessage(reachWords[r].description),
                        )}
                      </span>
                    </Label>
                  </div>
                ))}
              </RadioGroup>
            </CardContent>
          </Card>
        ) : null}
        <Card>
          <CardContent className="flex flex-col gap-4 pt-6">
            <Field label={intl.formatMessage(m("migration.new.name"))}>
              <Input
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder={intl.formatMessage(m("migration.new.namePlaceholder"))}
              />
            </Field>
            {reach === "addon" ? (
              <div className="flex items-start gap-2">
                <Checkbox
                  id={`${ids}-addon-ssh`}
                  checked={addonSSH}
                  onCheckedChange={(v) => setAddonSSH(v === true)}
                  className="mt-0.5"
                />
                <Label htmlFor={`${ids}-addon-ssh`} className="flex flex-col items-start gap-0.5">
                  <span>{intl.formatMessage(m("migration.new.addonSSH"))}</span>
                  <span className="font-normal text-muted-foreground text-sm">
                    {intl.formatMessage(m("migration.new.addonSSHDescription"))}
                  </span>
                </Label>
              </div>
            ) : null}
            {overSSH ? (
              <>
                <div className="grid gap-4 sm:grid-cols-[1fr_8rem]">
                  <Field
                    label={intl.formatMessage(m("migration.new.host"))}
                    description={intl.formatMessage(m("migration.new.hostDescription"))}
                    required
                  >
                    <Input
                      value={host}
                      onChange={(e) => setHost(e.target.value)}
                      autoComplete="off"
                      spellCheck={false}
                    />
                  </Field>
                  <Field label={intl.formatMessage(m("migration.new.port"))}>
                    <Input
                      value={port}
                      onChange={(e) => setPort(e.target.value)}
                      inputMode="numeric"
                      placeholder="22"
                    />
                  </Field>
                </div>
                <Field
                  label={intl.formatMessage(m("migration.new.user"))}
                  description={intl.formatMessage(m("migration.new.userDescription"))}
                >
                  <Input
                    value={user}
                    onChange={(e) => setUser(e.target.value)}
                    autoComplete="off"
                    spellCheck={false}
                  />
                </Field>
                <fieldset className="flex flex-col gap-2">
                  <legend className="font-medium text-sm">
                    {intl.formatMessage(m("migration.new.auth"))}
                  </legend>
                  <RadioGroup
                    value={auth}
                    onValueChange={(v) => setAuth(v === "key" ? "key" : "password")}
                    className="flex gap-6"
                  >
                    {(["password", "key"] as const).map((a) => (
                      <div key={a} className="flex items-center gap-2">
                        <RadioGroupItem value={a} id={`${ids}-auth-${a}`} />
                        <Label htmlFor={`${ids}-auth-${a}`}>
                          {intl.formatMessage(
                            a === "key" ? m("migration.new.key") : m("migration.new.password"),
                          )}
                        </Label>
                      </div>
                    ))}
                  </RadioGroup>
                </fieldset>
                {auth === "key" ? (
                  <Field
                    label={intl.formatMessage(m("migration.new.key"))}
                    description={intl.formatMessage(m("migration.new.keyDescription"))}
                    required
                  >
                    <Textarea
                      value={secret}
                      onChange={(e) => setSecret(e.target.value)}
                      rows={6}
                      className="font-mono"
                      spellCheck={false}
                    />
                  </Field>
                ) : (
                  <Field label={intl.formatMessage(m("migration.new.password"))} required>
                    <Input
                      type="password"
                      value={secret}
                      onChange={(e) => setSecret(e.target.value)}
                      autoComplete="new-password"
                    />
                  </Field>
                )}
              </>
            ) : null}
            {reach === "upload" ? (
              <>
                <Field
                  label={intl.formatMessage(m("migration.new.archive"))}
                  description={intl.formatMessage(m("migration.new.archiveDescription"))}
                  error={
                    bad.archive ? intl.formatMessage(m("migration.new.archiveBad")) : undefined
                  }
                  required
                >
                  <Input
                    type="file"
                    accept={archiveTypes}
                    onChange={(e) => setArchive(e.target.files?.[0] ?? null)}
                  />
                </Field>
                <Field
                  label={intl.formatMessage(m("migration.new.sha256"))}
                  description={intl.formatMessage(m("migration.new.archiveSha256Description"))}
                  error={
                    bad.archiveSum ? intl.formatMessage(m("migration.new.sha256Bad")) : undefined
                  }
                >
                  <Input
                    value={archiveSum}
                    onChange={(e) => setArchiveSum(e.target.value)}
                    autoComplete="off"
                    spellCheck={false}
                    className="font-mono"
                  />
                </Field>
              </>
            ) : null}
            {reach === "download" || reach === "api" ? (
              <HTTPSFields reach={reach} value={https} onChange={setHTTPS} bad={bad} />
            ) : null}
            {reach === "mounted" ? (
              <Field
                label={intl.formatMessage(m("migration.new.path"))}
                description={words(
                  chosen,
                  "path.description",
                  intl.formatMessage(m("migration.new.pathDescription")),
                )}
                error={bad.path ? intl.formatMessage(m("migration.new.pathBad")) : undefined}
                required
              >
                <Input
                  value={path}
                  onChange={(e) => setPath(e.target.value)}
                  placeholder={words(chosen, "path.example", "/mnt/old-server")}
                  translate="no"
                  autoComplete="off"
                  spellCheck={false}
                />
              </Field>
            ) : null}
            <SourceFields source={chosen} fields={fields} values={options} onChange={setOptions} />
            {reach === "addon" ? (
              <AddonOptions
                value={addonOptions}
                onChange={setAddonOptions}
                problems={optionProblems}
              />
            ) : null}
          </CardContent>
        </Card>
        {overSSH ? (
          <Card>
            <CardHeader>
              <CardTitle>{intl.formatMessage(m("migration.new.keys"))}</CardTitle>
            </CardHeader>
            <CardContent className="flex flex-col gap-4">
              <p className="text-muted-foreground text-sm">
                {intl.formatMessage(m("migration.new.keysDescription"))}
              </p>
              <Button
                type="button"
                variant="outline"
                className="self-start"
                disabled={host.trim() === "" || looking}
                onClick={lookUp}
              >
                <KeyRound aria-hidden="true" />
                {intl.formatMessage(m("migration.new.lookUp"))}
              </Button>
              {problem ? <Alert tone="danger">{problem}</Alert> : null}
              {keys && keys.length === 0 ? (
                <Alert tone="warning">{intl.formatMessage(m("migration.new.noKeys"))}</Alert>
              ) : null}
              {keys && keys.length > 0 ? (
                <RadioGroup
                  value={fingerprint}
                  onValueChange={setFingerprint}
                  aria-label={intl.formatMessage(m("migration.new.keys"))}
                >
                  {keys.map((k) => (
                    <div key={k.fingerprint} className="flex items-center gap-3">
                      <RadioGroupItem value={k.fingerprint} id={`${ids}-${k.fingerprint}`} />
                      <Label htmlFor={`${ids}-${k.fingerprint}`} className="flex flex-wrap gap-2">
                        <span>{k.type}</span>
                        <code className="break-all font-mono text-sm">{k.fingerprint}</code>
                      </Label>
                    </div>
                  ))}
                </RadioGroup>
              ) : null}
              {fingerprint ? (
                <div className="flex items-center gap-2">
                  <Checkbox
                    id={`${ids}-confirm`}
                    checked={confirmed}
                    onCheckedChange={(v) => setConfirmed(v === true)}
                  />
                  <Label htmlFor={`${ids}-confirm`}>
                    {intl.formatMessage(m("migration.new.confirm"))}
                  </Label>
                </div>
              ) : null}
            </CardContent>
          </Card>
        ) : null}
        <div className="flex justify-end">
          <Button type="submit" disabled={!ready || change.busy}>
            {intl.formatMessage(m("migration.new.create"))}
          </Button>
        </div>
      </Form>
      {change.dialog}
    </div>
  );
}

/** Where an archive fetched over HTTPS or an API is, and how the migration signs in to it. */
function HTTPSFields({
  reach,
  value,
  onChange,
  bad,
}: {
  reach: "download" | "api";
  value: HTTPS;
  onChange: (next: HTTPS) => void;
  bad: { url: boolean; cert: boolean; httpsSum: boolean };
}) {
  const intl = useIntl();
  const set = (patch: Partial<HTTPS>) => onChange({ ...value, ...patch });
  return (
    <>
      <Field
        label={intl.formatMessage(m("migration.new.url"))}
        description={intl.formatMessage(
          reach === "download"
            ? m("migration.new.downloadUrlDescription")
            : m("migration.new.apiUrlDescription"),
        )}
        error={bad.url ? intl.formatMessage(m("migration.new.urlBad")) : undefined}
        required
      >
        <Input
          type="url"
          value={value.url}
          onChange={(e) => set({ url: e.target.value })}
          placeholder={
            reach === "download"
              ? "https://old.example.com/backups/full.tar.gz"
              : "https://old.example.com:2087/"
          }
          autoComplete="off"
          spellCheck={false}
        />
      </Field>
      <Field
        label={intl.formatMessage(m("migration.new.token"))}
        description={intl.formatMessage(m("migration.new.tokenDescription"))}
        required={reach === "api"}
      >
        <Input
          type="password"
          value={value.token}
          onChange={(e) => set({ token: e.target.value })}
          autoComplete="new-password"
        />
      </Field>
      <div className="grid gap-4 sm:grid-cols-2">
        <Field
          label={intl.formatMessage(m("migration.new.header"))}
          description={intl.formatMessage(m("migration.new.headerDescription"))}
        >
          <Input
            value={value.header}
            onChange={(e) => set({ header: e.target.value })}
            placeholder="Authorization"
            translate="no"
            autoComplete="off"
            spellCheck={false}
          />
        </Field>
        <Field
          label={intl.formatMessage(m("migration.new.prefix"))}
          description={intl.formatMessage(m("migration.new.prefixDescription"))}
        >
          <Input
            value={value.prefix}
            onChange={(e) => set({ prefix: e.target.value })}
            placeholder="Bearer "
            translate="no"
            autoComplete="off"
            spellCheck={false}
          />
        </Field>
      </div>
      <Field
        label={intl.formatMessage(m("migration.new.certSha256"))}
        description={intl.formatMessage(m("migration.new.certSha256Description"))}
        error={bad.cert ? intl.formatMessage(m("migration.new.sha256Bad")) : undefined}
      >
        <Input
          value={value.certSha256}
          onChange={(e) => set({ certSha256: e.target.value })}
          autoComplete="off"
          spellCheck={false}
          className="font-mono"
        />
      </Field>
      {reach === "download" ? (
        <Field
          label={intl.formatMessage(m("migration.new.sha256"))}
          description={intl.formatMessage(m("migration.new.downloadSha256Description"))}
          error={bad.httpsSum ? intl.formatMessage(m("migration.new.sha256Bad")) : undefined}
        >
          <Input
            value={value.sha256}
            onChange={(e) => set({ sha256: e.target.value })}
            autoComplete="off"
            spellCheck={false}
            className="font-mono"
          />
        </Field>
      ) : null}
    </>
  );
}

/** Why each setting of an add-on's importer can't be kept, by its row. */
function addonOptionProblems(options: AddonOption[]): Map<number, "name" | "twice"> {
  const out = new Map<number, "name" | "twice">();
  const seen = new Set<string>();
  for (const o of options) {
    const name = o.name.trim();
    if (name === "" && o.value === "") {
      continue;
    }
    if (!optionName.test(name)) {
      out.set(o.id, "name");
    } else if (seen.has(name)) {
      out.set(o.id, "twice");
    }
    seen.add(name);
  }
  return out;
}

/**
 * The settings of an add-on's importer, which only its add-on describes:
 * each by its name, those named as secrets kept apart and never shown
 * again.
 */
function AddonOptions({
  value,
  onChange,
  problems,
}: {
  value: AddonOption[];
  onChange: (next: AddonOption[]) => void;
  problems: Map<number, "name" | "twice">;
}) {
  const intl = useIntl();
  const set = (id: number, patch: Partial<AddonOption>) =>
    onChange(value.map((o) => (o.id === id ? { ...o, ...patch } : o)));
  return (
    <fieldset className="flex flex-col gap-3">
      <legend className="font-medium text-sm">
        {intl.formatMessage(m("migration.new.addonOptions"))}
      </legend>
      <p className="text-muted-foreground text-sm">
        {intl.formatMessage(m("migration.new.addonOptionsDescription"), {
          names: intl.formatList(secretOptions, { type: "disjunction" }),
        })}
      </p>
      {value.map((o, i) => {
        const problem = problems.get(o.id);
        const secret = secretOptions.includes(o.name.trim());
        return (
          <div key={o.id} className="grid items-start gap-3 sm:grid-cols-[12rem_1fr_auto]">
            <Field
              label={intl.formatMessage(m("migration.new.addonOptionName"), { n: i + 1 })}
              error={
                problem === "name"
                  ? intl.formatMessage(m("migration.new.addonOptionBad"))
                  : problem === "twice"
                    ? intl.formatMessage(m("migration.new.addonOptionTwice"))
                    : undefined
              }
            >
              <Input
                value={o.name}
                onChange={(e) => set(o.id, { name: e.target.value })}
                autoComplete="off"
                spellCheck={false}
              />
            </Field>
            <Field
              label={intl.formatMessage(m("migration.new.addonOptionValue"), { n: i + 1 })}
              description={secret ? intl.formatMessage(m("migration.new.secret")) : undefined}
            >
              <Input
                type={secret ? "password" : "text"}
                value={o.value}
                onChange={(e) => set(o.id, { value: e.target.value })}
                autoComplete={secret ? "new-password" : "off"}
                spellCheck={false}
              />
            </Field>
            <Button
              type="button"
              variant="ghost"
              size="icon"
              className="sm:mt-6"
              aria-label={intl.formatMessage(m("migration.new.addonOptionRemove"), {
                name: o.name.trim() || i + 1,
              })}
              onClick={() => onChange(value.filter((x) => x.id !== o.id))}
            >
              <Trash2 aria-hidden="true" />
            </Button>
          </div>
        );
      })}
      <Button
        type="button"
        variant="outline"
        className="self-start"
        onClick={() =>
          onChange([
            ...value,
            { id: Math.max(0, ...value.map((o) => o.id)) + 1, name: "", value: "" },
          ])
        }
      >
        <Plus aria-hidden="true" />
        {intl.formatMessage(m("migration.new.addonOptionAdd"))}
      </Button>
    </fieldset>
  );
}

/**
 * The catalog's own words for a part of a source Racksail comes with, when
 * it has them, and the fallback otherwise, as for an add-on's.
 */
function useSourceWords(): (
  source: SourceInfo | undefined,
  part: string,
  fallback: string,
) => string {
  const intl = useIntl();
  return (source, part, fallback) => {
    const id = `migration.source.${source?.name}.${part}`;
    return source && !source.owner && Object.hasOwn(intl.messages, id)
      ? intl.formatMessage({ id })
      : fallback;
  };
}

/**
 * A source's field in the person's words: for a source Racksail comes
 * with, from its catalog by the source's and the field's names, when the
 * catalog has them; in the words the source gives otherwise, as only an
 * add-on knows its own. Choices are worded the same way, and shown as
 * they are when the catalog has no words for them.
 */
function useFieldWords(): (
  source: SourceInfo | undefined,
  f: SourceField,
) => { title: string; description: string; choice: (c: string) => string } {
  const words = useSourceWords();
  return (source, f) => ({
    title: words(source, `field.${f.name}.title`, f.title),
    description: words(source, `field.${f.name}.description`, f.description ?? ""),
    choice: (c) => words(source, `field.${f.name}.choice.${c}`, c),
  });
}

/**
 * A source's own settings, as its fields describe them. Secret ones are
 * kept apart and never shown again.
 */
function SourceFields({
  source,
  fields,
  values,
  onChange,
}: {
  source: SourceInfo | undefined;
  fields: SourceField[];
  values: Record<string, string>;
  onChange: (next: Record<string, string>) => void;
}) {
  const intl = useIntl();
  const fieldWords = useFieldWords();
  return fields.map((f) => {
    const value = values[f.name] ?? "";
    const set = (v: string) => onChange({ ...values, [f.name]: v });
    const kept = f.secret ? intl.formatMessage(m("migration.new.secret")) : "";
    const words = fieldWords(source, f);
    const description = [words.description, kept].filter(Boolean).join(" ");
    return (
      <Field key={f.name} label={words.title} description={description} required={f.required}>
        {f.choices?.length ? (
          <Select value={value} onValueChange={set}>
            <SelectTrigger>
              <SelectValue placeholder={intl.formatMessage(m("migration.new.choose"))} />
            </SelectTrigger>
            <SelectContent>
              {f.choices.map((c) => (
                <SelectItem key={c} value={c}>
                  {words.choice(c)}
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        ) : f.multiline ? (
          <Textarea
            value={value}
            onChange={(e) => set(e.target.value)}
            rows={f.secret ? 6 : 4}
            className={f.secret ? "font-mono" : undefined}
            spellCheck={false}
          />
        ) : (
          <Input
            type={f.secret ? "password" : "text"}
            value={value}
            onChange={(e) => set(e.target.value)}
            autoComplete={f.secret ? "new-password" : "off"}
            spellCheck={false}
          />
        )}
      </Field>
    );
  });
}

export default function NewMigrationScreen() {
  return <MigrationScreen>{(kind) => <NewMigration kind={kind} />}</MigrationScreen>;
}
