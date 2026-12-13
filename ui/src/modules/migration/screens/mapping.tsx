import { Plus, Trash2 } from "lucide-react";
import { type FormEvent, useId, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Checkbox, Switch } from "@/design/components/ui/choice";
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
import { EmptyState } from "@/design/components/ui/states";
import { useFormat } from "@/lib/format";
import { list, type Mapping, type Migration, type SiteMapping } from "../api";
import { m } from "../m";
import { runtimeWords } from "../shared";
import type { PanelProps } from "./panels";

const runtimes = ["php", "static", "node", "python", "ruby"] as const;
type Runtime = (typeof runtimes)[number];

type Engine = "mariadb" | "mysql" | "postgresql";

/** A directory of the source on the mapping screen, found by the scan or added by hand. */
export interface SiteDraft {
  path: string;
  use: boolean;
  /** Whether it was added by hand rather than found. */
  added: boolean;
  sizeBytes?: number;
  domain: string;
  aliases: string;
  root: string;
  runtime: Runtime;
  version: string;
  databases: string[];
  exclude: string;
  /** The user its files are read as on the source; empty for the one the scan found. */
  user: string;
  /** Who the scan found its files are read as, unless people choose another. */
  readAs?: string;
  /** A directory others than root may change, which leaves the choice to people. */
  shared?: string;
}

interface MailboxDraft {
  address: string;
  username: string;
  password: string;
}

function asRuntime(r: string | undefined): Runtime {
  return (runtimes as readonly string[]).includes(r ?? "") ? (r as Runtime) : "php";
}

/** The sites of a mapping as drafts: the directories the scan found, then those added by hand. */
export function siteDrafts(mig: Migration): SiteDraft[] {
  const mapping: Mapping = mig.spec.mapping ?? {};
  const mapped = list(mapping.sites);
  const draft = (path: string, s: SiteMapping | undefined, found?: SiteDraft): SiteDraft => ({
    path,
    use: Boolean(s),
    added: !found,
    ...(found?.sizeBytes ? { sizeBytes: found.sizeBytes } : {}),
    domain: s?.domain ?? found?.domain ?? "",
    aliases: list(s?.aliases).join(" "),
    root: s?.root ?? found?.root ?? "",
    runtime: asRuntime(s?.runtime ?? found?.runtime),
    version: s?.runtimeVersion ?? "",
    databases: list(s?.databases),
    exclude: list(s?.exclude).join("\n"),
    user: s?.user ?? "",
    ...(found?.readAs ? { readAs: found.readAs } : {}),
    ...(found?.shared ? { shared: found.shared } : {}),
  });
  const out = list(mig.status?.discovery?.directories).map((d) =>
    draft(
      d.path,
      mapped.find((s) => s.path === d.path),
      {
        path: d.path,
        use: false,
        added: false,
        ...(d.sizeBytes ? { sizeBytes: d.sizeBytes } : {}),
        domain: d.domain ?? "",
        aliases: "",
        root: d.root ?? "",
        runtime: asRuntime(d.runtime),
        version: "",
        databases: [],
        exclude: "",
        user: "",
        ...(d.readAs ? { readAs: d.readAs } : {}),
        ...(d.shared ? { shared: d.shared } : {}),
      },
    ),
  );
  for (const s of mapped) {
    if (!out.some((d) => d.path === s.path)) {
      out.push(draft(s.path, s));
    }
  }
  return out;
}

/** The site mappings the drafts come to: those that come over and have a domain. */
export function siteMappings(
  drafts: readonly SiteDraft[],
  databases: readonly string[],
): SiteMapping[] {
  const words = (s: string) => s.split(/[\s,]+/).filter((w) => w !== "");
  return drafts
    .filter((s) => s.use && s.path.trim() !== "" && s.domain.trim() !== "")
    .map((s) => {
      const aliases = words(s.aliases.toLowerCase());
      const exclude = s.exclude
        .split("\n")
        .map((l) => l.trim())
        .filter((l) => l !== "");
      const dbs = s.databases.filter((d) => databases.includes(d));
      return {
        path: s.path.trim(),
        domain: s.domain.trim().toLowerCase(),
        runtime: s.runtime,
        ...(aliases.length > 0 ? { aliases } : {}),
        ...(s.root.trim() ? { root: s.root.trim() } : {}),
        ...(s.version.trim() ? { runtimeVersion: s.version.trim() } : {}),
        ...(dbs.length > 0 ? { databases: dbs } : {}),
        ...(exclude.length > 0 ? { exclude } : {}),
        ...(s.user.trim() ? { user: s.user.trim() } : {}),
      };
    });
}

/** The mapping of a server that is no panel: what becomes sites, databases and mailboxes. */
export function MappingPanel({ mig, kind, change, editable }: PanelProps) {
  const intl = useIntl();
  const format = useFormat();
  const ids = useId();
  const discovery = mig.status?.discovery;
  const mapping: Mapping = mig.spec.mapping ?? {};
  const [account, setAccount] = useState(mapping.account ?? "");
  const [email, setEmail] = useState(mapping.email ?? "");
  const [sites, setSites] = useState<SiteDraft[]>(() => siteDrafts(mig));
  const [newPath, setNewPath] = useState("");
  const [databases, setDatabases] = useState<Record<string, boolean>>(() =>
    Object.fromEntries(list(mapping.databases).map((d) => [`${d.engine}/${d.name}`, true])),
  );
  const [mailboxes, setMailboxes] = useState<MailboxDraft[]>(() =>
    list(mapping.mailboxes).map((mb) => ({
      address: mb.address,
      username: mb.username ?? "",
      password: "",
    })),
  );
  const [imapHost, setImapHost] = useState(mig.spec.settings.mail?.host ?? "");
  const [imapPort, setImapPort] = useState(
    mig.spec.settings.mail?.port ? String(mig.spec.settings.mail.port) : "",
  );
  const [starttls, setStarttls] = useState(mig.spec.settings.mail?.starttls === true);
  if (!discovery) {
    return <EmptyState className="mt-4" title={intl.formatMessage(m("migration.mapping.empty"))} />;
  }
  const kept = new Set(list(mig.status?.mailPasswords));
  // The databases that come over: those the scan found that are ticked,
  // and those mapped before that it didn't find this time.
  const found = list(discovery.databases).map((d) => ({
    engine: d.engine as Engine,
    name: d.name,
    sizeBytes: d.sizeBytes,
  }));
  const all = [
    ...found,
    ...list(mapping.databases)
      .filter((d) => !found.some((f) => f.engine === d.engine && f.name === d.name))
      .map((d) => ({ engine: d.engine as Engine, name: d.name, sizeBytes: undefined })),
  ];
  const chosenDatabases = all.filter((d) => databases[`${d.engine}/${d.name}`]);
  const databaseNames = chosenDatabases.map((d) => d.name);
  const setSite = (i: number, next: Partial<SiteDraft>) =>
    setSites((all) => all.map((s, j) => (j === i ? { ...s, ...next } : s)));
  const addSite = () => {
    const path = newPath.trim();
    if (!path.startsWith("/") || sites.some((s) => s.path === path)) {
      return;
    }
    setSites((all) => [
      ...all,
      {
        path,
        use: true,
        added: true,
        domain: "",
        aliases: "",
        root: "",
        runtime: "php",
        version: "",
        databases: [],
        exclude: "",
        user: "",
      },
    ]);
    setNewPath("");
  };
  const setMailbox = (i: number, next: Partial<MailboxDraft>) =>
    setMailboxes((all) => all.map((mb, j) => (j === i ? { ...mb, ...next } : mb)));
  const save = (event: FormEvent) => {
    event.preventDefault();
    // Only the passwords typed now go, and the migration keeps the others.
    const passwords: Record<string, string> = {};
    const boxes = mailboxes
      .filter((mb) => mb.address.trim() !== "")
      .map((mb) => {
        const address = mb.address.trim().toLowerCase();
        const username = mb.username.trim();
        if (mb.password !== "") {
          passwords[username || address] = mb.password;
        }
        return { address, ...(username ? { username } : {}) };
      });
    const next: Mapping = {
      ...(account.trim() ? { account: account.trim() } : {}),
      ...(email.trim() ? { email: email.trim() } : {}),
      sites: siteMappings(sites, databaseNames),
      databases: chosenDatabases.map((d) => ({ engine: d.engine, name: d.name })),
      mailboxes: boxes,
    };
    const port = Number.parseInt(imapPort, 10) || 0;
    const settings = {
      ...mig.spec.settings,
      ...(imapHost.trim()
        ? {
            mail: {
              ...(mig.spec.settings.mail ?? {}),
              host: imapHost.trim(),
              ...(port > 0 ? { port } : {}),
              ...(starttls ? { starttls: true } : {}),
            },
          }
        : {}),
    };
    const secrets =
      Object.keys(passwords).length > 0
        ? { "settings.mail.passwords": JSON.stringify(passwords) }
        : undefined;
    change.update(
      {
        title: intl.formatMessage(m("migration.mapping.change")),
        onApplied: () => setMailboxes((all) => all.map((mb) => ({ ...mb, password: "" }))),
      },
      kind,
      mig,
      { ...mig.spec, settings, mapping: next },
      secrets,
    );
  };
  return (
    <Form className="mt-4 flex flex-col gap-6" onSubmit={save}>
      <p className="max-w-prose text-muted-foreground">
        {intl.formatMessage(m("migration.mapping.description"))}
      </p>
      <div className="grid gap-4 sm:grid-cols-2">
        <Field label={intl.formatMessage(m("migration.mapping.account"))}>
          <Input
            value={account}
            disabled={!editable}
            onChange={(e) => setAccount(e.target.value)}
          />
        </Field>
        <Field
          label={intl.formatMessage(m("migration.mapping.email"))}
          description={intl.formatMessage(m("migration.mapping.emailDescription"))}
        >
          <Input
            type="email"
            value={email}
            disabled={!editable}
            onChange={(e) => setEmail(e.target.value)}
          />
        </Field>
      </div>
      <Card>
        <CardHeader>
          <CardTitle>{intl.formatMessage(m("migration.mapping.directories"))}</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-3">
          {sites.length === 0 ? (
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("migration.mapping.noDirectories"))}
            </p>
          ) : null}
          {sites.map((s, i) => (
            <fieldset
              key={s.path}
              className="flex flex-col gap-3 rounded-md border border-border p-3"
              aria-label={s.path}
            >
              <div className="flex flex-wrap items-center gap-2">
                <Checkbox
                  id={`${ids}-site-${i}`}
                  checked={s.use}
                  disabled={!editable}
                  onCheckedChange={(v) => setSite(i, { use: v === true })}
                />
                <Label htmlFor={`${ids}-site-${i}`} className="font-mono text-sm">
                  {s.path}
                </Label>
                {s.sizeBytes ? (
                  <span className="text-muted-foreground text-sm">{format.bytes(s.sizeBytes)}</span>
                ) : null}
                {s.added && editable ? (
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    className="ms-auto"
                    onClick={() => setSites((all) => all.filter((_, j) => j !== i))}
                  >
                    <Trash2 aria-hidden="true" className="size-4" />
                    {intl.formatMessage(m("migration.mapping.remove"))}
                  </Button>
                ) : null}
              </div>
              {s.use ? (
                <div className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3">
                  <Field label={intl.formatMessage(m("migration.mapping.column.domain"))}>
                    <Input
                      value={s.domain}
                      disabled={!editable}
                      onChange={(e) => setSite(i, { domain: e.target.value })}
                    />
                  </Field>
                  <Field
                    label={intl.formatMessage(m("migration.mapping.aliases"))}
                    description={intl.formatMessage(m("migration.mapping.aliasesDescription"))}
                  >
                    <Input
                      value={s.aliases}
                      disabled={!editable}
                      onChange={(e) => setSite(i, { aliases: e.target.value })}
                    />
                  </Field>
                  <Field label={intl.formatMessage(m("migration.mapping.column.root"))}>
                    <Input
                      value={s.root}
                      disabled={!editable}
                      placeholder="public"
                      translate="no"
                      onChange={(e) => setSite(i, { root: e.target.value })}
                    />
                  </Field>
                  <Field label={intl.formatMessage(m("migration.mapping.column.runtime"))}>
                    <Select
                      value={s.runtime}
                      disabled={!editable}
                      onValueChange={(runtime) => setSite(i, { runtime: asRuntime(runtime) })}
                    >
                      <SelectTrigger>
                        <SelectValue />
                      </SelectTrigger>
                      <SelectContent>
                        {runtimes.map((r) => (
                          <SelectItem key={r} value={r}>
                            {intl.formatMessage(runtimeWords[r])}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </Field>
                  {s.runtime !== "static" ? (
                    <Field
                      label={intl.formatMessage(m("migration.mapping.version"))}
                      description={intl.formatMessage(m("migration.mapping.versionDescription"))}
                    >
                      <Input
                        value={s.version}
                        disabled={!editable}
                        placeholder={s.runtime === "php" ? "8.3" : ""}
                        className="max-w-32"
                        onChange={(e) => setSite(i, { version: e.target.value })}
                      />
                    </Field>
                  ) : null}
                  <Field
                    label={intl.formatMessage(m("migration.mapping.exclude"))}
                    description={intl.formatMessage(m("migration.mapping.excludeDescription"))}
                  >
                    <Textarea
                      value={s.exclude}
                      disabled={!editable}
                      rows={2}
                      className="font-mono"
                      spellCheck={false}
                      onChange={(e) => setSite(i, { exclude: e.target.value })}
                    />
                  </Field>
                  <Field
                    label={intl.formatMessage(m("migration.mapping.user"))}
                    description={intl.formatMessage(
                      m(
                        s.shared
                          ? "migration.mapping.userSharedDescription"
                          : s.readAs
                            ? "migration.mapping.userFoundDescription"
                            : "migration.mapping.userDescription",
                      ),
                      { user: s.readAs, dir: s.shared },
                    )}
                  >
                    <Input
                      value={s.user}
                      disabled={!editable}
                      placeholder={s.readAs ?? ""}
                      className="max-w-48 font-mono"
                      spellCheck={false}
                      autoComplete="off"
                      maxLength={32}
                      pattern="[A-Za-z_][A-Za-z0-9_.\-]*"
                      onChange={(e) => setSite(i, { user: e.target.value })}
                    />
                  </Field>
                  {databaseNames.length > 0 ? (
                    <fieldset className="flex flex-col gap-2 sm:col-span-2 lg:col-span-3">
                      <legend className="mb-1 font-medium text-sm">
                        {intl.formatMessage(m("migration.mapping.siteDatabases"))}
                      </legend>
                      <div className="flex flex-wrap gap-4">
                        {databaseNames.map((name) => (
                          <div key={name} className="flex items-center gap-2">
                            <Checkbox
                              id={`${ids}-site-${i}-db-${name}`}
                              checked={s.databases.includes(name)}
                              disabled={!editable}
                              onCheckedChange={(v) =>
                                setSite(i, {
                                  databases:
                                    v === true
                                      ? [...s.databases, name]
                                      : s.databases.filter((d) => d !== name),
                                })
                              }
                            />
                            <Label htmlFor={`${ids}-site-${i}-db-${name}`} className="font-normal">
                              {name}
                            </Label>
                          </div>
                        ))}
                      </div>
                    </fieldset>
                  ) : null}
                </div>
              ) : null}
            </fieldset>
          ))}
          {editable ? (
            <div className="flex flex-wrap items-end gap-2">
              <Field
                label={intl.formatMessage(m("migration.mapping.addDirectory"))}
                description={intl.formatMessage(m("migration.mapping.addDirectoryDescription"))}
                className="min-w-64 flex-1"
              >
                <Input
                  value={newPath}
                  placeholder="/home/acme/shop.example.com"
                  translate="no"
                  className="font-mono"
                  onChange={(e) => setNewPath(e.target.value)}
                  onKeyDown={(e) => {
                    if (e.key === "Enter") {
                      e.preventDefault();
                      addSite();
                    }
                  }}
                />
              </Field>
              <Button
                type="button"
                variant="outline"
                disabled={
                  !newPath.trim().startsWith("/") || sites.some((s) => s.path === newPath.trim())
                }
                onClick={addSite}
              >
                <Plus aria-hidden="true" className="size-4" />
                {intl.formatMessage(m("migration.mapping.add"))}
              </Button>
            </div>
          ) : null}
        </CardContent>
      </Card>
      {all.length > 0 ? (
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("migration.mapping.databases"))}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-2">
            {all.map((d) => {
              const key = `${d.engine}/${d.name}`;
              return (
                <div key={key} className="flex items-center gap-2">
                  <Checkbox
                    id={`${ids}-${key}`}
                    checked={databases[key] === true}
                    disabled={!editable}
                    onCheckedChange={(v) => setDatabases((all) => ({ ...all, [key]: v === true }))}
                  />
                  <Label htmlFor={`${ids}-${key}`}>
                    {d.name}{" "}
                    <span className="text-muted-foreground">
                      ({d.engine}
                      {d.sizeBytes ? `, ${format.bytes(d.sizeBytes)}` : ""})
                    </span>
                  </Label>
                </div>
              );
            })}
          </CardContent>
        </Card>
      ) : null}
      <Card>
        <CardHeader>
          <CardTitle>{intl.formatMessage(m("migration.mapping.mailboxes"))}</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <div className="grid gap-4 sm:grid-cols-[1fr_8rem]">
            <Field label={intl.formatMessage(m("migration.mapping.imapHost"))}>
              <Input
                value={imapHost}
                disabled={!editable}
                onChange={(e) => setImapHost(e.target.value)}
              />
            </Field>
            <Field label={intl.formatMessage(m("migration.mapping.imapPort"))}>
              <Input
                value={imapPort}
                disabled={!editable}
                inputMode="numeric"
                placeholder="993"
                onChange={(e) => setImapPort(e.target.value)}
              />
            </Field>
          </div>
          <div className="flex items-center gap-2">
            <Switch
              id={`${ids}-starttls`}
              checked={starttls}
              disabled={!editable}
              onCheckedChange={setStarttls}
            />
            <Label htmlFor={`${ids}-starttls`}>
              {intl.formatMessage(m("migration.mapping.starttls"))}
            </Label>
          </div>
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("migration.mapping.mailboxesDescription"))}
          </p>
          {mailboxes.map((mb, i) => {
            const user = mb.username.trim() || mb.address.trim().toLowerCase();
            return (
              <fieldset
                // biome-ignore lint/suspicious/noArrayIndexKey: rows have no identity until their address is typed
                key={i}
                className="grid items-end gap-3 sm:grid-cols-[minmax(0,1fr)_minmax(0,1fr)_minmax(0,1fr)_auto]"
                aria-label={mb.address || intl.formatMessage(m("migration.mapping.newMailbox"))}
              >
                <Field label={intl.formatMessage(m("migration.mapping.address"))}>
                  <Input
                    type="email"
                    value={mb.address}
                    disabled={!editable}
                    onChange={(e) => setMailbox(i, { address: e.target.value })}
                  />
                </Field>
                <Field label={intl.formatMessage(m("migration.mapping.username"))}>
                  <Input
                    value={mb.username}
                    disabled={!editable}
                    placeholder={mb.address}
                    onChange={(e) => setMailbox(i, { username: e.target.value })}
                  />
                </Field>
                <Field label={intl.formatMessage(m("migration.mapping.password"))}>
                  <Input
                    type="password"
                    autoComplete="new-password"
                    value={mb.password}
                    disabled={!editable}
                    placeholder={
                      kept.has(user) ? intl.formatMessage(m("migration.mapping.passwordKept")) : ""
                    }
                    onChange={(e) => setMailbox(i, { password: e.target.value })}
                  />
                </Field>
                {editable ? (
                  <Button
                    type="button"
                    variant="ghost"
                    size="sm"
                    aria-label={intl.formatMessage(m("migration.mapping.removeMailbox"), {
                      address: mb.address,
                    })}
                    onClick={() => setMailboxes((all) => all.filter((_, j) => j !== i))}
                  >
                    <Trash2 aria-hidden="true" className="size-4" />
                  </Button>
                ) : null}
              </fieldset>
            );
          })}
          {editable ? (
            <Button
              type="button"
              variant="outline"
              className="self-start"
              onClick={() =>
                setMailboxes((all) => [...all, { address: "", username: "", password: "" }])
              }
            >
              <Plus aria-hidden="true" className="size-4" />
              {intl.formatMessage(m("migration.mapping.addMailbox"))}
            </Button>
          ) : null}
        </CardContent>
      </Card>
      {editable ? (
        <Button type="submit" className="self-start" disabled={change.busy}>
          {intl.formatMessage(m("migration.mapping.save"))}
        </Button>
      ) : null}
    </Form>
  );
}
