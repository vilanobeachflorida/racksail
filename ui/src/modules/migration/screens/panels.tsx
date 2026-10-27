import { ExternalLink } from "lucide-react";
import { type FormEvent, useId, useMemo, useState } from "react";
import { useIntl } from "react-intl";
import type { Kind } from "@/app/screens/resources/kinds";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Checkbox, Switch } from "@/design/components/ui/choice";
import { Alert, Badge } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Input, Textarea } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { EmptyState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useFormat } from "@/lib/format";
import { type AccountChoice, list, type Mapping, type Migration } from "../api";
import type { Change } from "../change";
import { m } from "../m";
import { useWarningText } from "../shared";

interface PanelProps {
  mig: Migration;
  kind: Kind;
  change: Change;
  editable: boolean;
}

const severityTone = { blocking: "danger", warning: "warning", info: "info" } as const;

const outcomeWords = {
  native: m("migration.htaccess.native"),
  ignored: m("migration.htaccess.ignored"),
  setting: m("migration.htaccess.setting"),
  apache: m("migration.htaccess.apache"),
} as const;

/** What comes over, where it goes and what to know first. */
export function PlanPanel({ mig, kind, change, editable }: PanelProps) {
  const intl = useIntl();
  const format = useFormat();
  const warningText = useWarningText();
  const plan = mig.status?.plan;
  const initial = useMemo(() => {
    const out: Record<string, AccountChoice> = {};
    for (const a of list(plan?.accounts)) {
      out[a.source] = {
        source: a.source,
        ...(a.slug ? { slug: a.slug } : {}),
        ...(a.skip ? { skip: true } : {}),
      };
    }
    return out;
  }, [plan]);
  const [choices, setChoices] = useState<Record<string, AccountChoice>>({});
  const merged = { ...initial, ...choices };
  if (!plan) {
    return <EmptyState className="mt-4" title={intl.formatMessage(m("migration.plan.empty"))} />;
  }
  const save = (event: FormEvent) => {
    event.preventDefault();
    const accounts = Object.values(merged).map((c) => ({
      source: c.source,
      ...(c.slug ? { slug: c.slug } : {}),
      ...(c.skip ? { skip: true } : {}),
    }));
    change.update(
      {
        title: intl.formatMessage(m("migration.plan.saveChange")),
        onApplied: () => setChoices({}),
      },
      kind,
      mig,
      { ...mig.spec, selection: { ...(mig.spec.selection ?? {}), accounts } },
    );
  };
  const htaccess = Object.entries(mig.status?.htaccess ?? {});
  return (
    <div className="mt-4 flex flex-col gap-6">
      <Card>
        <CardHeader>
          <CardTitle>{intl.formatMessage(m("migration.plan.warnings"))}</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-2">
          {list(plan.warnings).length === 0 ? (
            <p className="text-muted-foreground">
              {intl.formatMessage(m("migration.plan.noWarnings"))}
            </p>
          ) : (
            list(plan.warnings).map((w) => (
              <Alert
                key={`${w.code} ${w.item ?? ""} ${w.account ?? ""} ${w.message}`}
                tone={severityTone[w.severity] ?? "info"}
              >
                {warningText(w)}
              </Alert>
            ))
          )}
        </CardContent>
      </Card>
      <form onSubmit={save}>
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("migration.plan.accounts"))}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            {plan.sizeBytes ? (
              <p className="text-muted-foreground text-sm">
                {intl.formatMessage(m("migration.plan.size"), {
                  size: format.bytes(plan.sizeBytes),
                })}
              </p>
            ) : null}
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>{intl.formatMessage(m("migration.plan.column.comes"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("migration.plan.column.source"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("migration.plan.column.slug"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("migration.plan.column.items"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("migration.plan.column.size"))}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {list(plan.accounts).map((a) => {
                  const choice = merged[a.source] ?? { source: a.source };
                  const set = (next: Partial<AccountChoice>) =>
                    setChoices((c) => ({ ...c, [a.source]: { ...choice, ...next } }));
                  return (
                    <TableRow key={a.source}>
                      <TableCell>
                        <Checkbox
                          checked={!choice.skip}
                          disabled={!editable || Boolean(a.account)}
                          aria-label={intl.formatMessage(m("migration.plan.column.comes"))}
                          onCheckedChange={(v) => set({ skip: v !== true })}
                        />
                      </TableCell>
                      <TableCell className="font-medium">{a.source}</TableCell>
                      <TableCell>
                        {a.account ? (
                          <Badge variant="success">
                            {intl.formatMessage(m("migration.plan.imported"))}
                          </Badge>
                        ) : (
                          <Input
                            value={choice.slug ?? a.slug ?? ""}
                            disabled={!editable || choice.skip === true}
                            aria-label={intl.formatMessage(m("migration.plan.column.slug"))}
                            onChange={(e) => set({ slug: e.target.value.toLowerCase() })}
                            className="max-w-48"
                          />
                        )}
                      </TableCell>
                      <TableCell>{intl.formatNumber(a.items)}</TableCell>
                      <TableCell>{a.sizeBytes ? format.bytes(a.sizeBytes) : ""}</TableCell>
                    </TableRow>
                  );
                })}
              </TableBody>
            </Table>
            {editable ? (
              <Button
                type="submit"
                variant="outline"
                className="self-start"
                disabled={Object.keys(choices).length === 0 || change.busy}
              >
                {intl.formatMessage(m("migration.plan.save"))}
              </Button>
            ) : null}
          </CardContent>
        </Card>
      </form>
      {list(plan.modules).length > 0 ? (
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("migration.plan.modules"))}</CardTitle>
          </CardHeader>
          <CardContent>
            <ul className="flex flex-col gap-2">
              {list(plan.modules).map((mod) => (
                <li key={mod.id} className="flex flex-wrap items-center gap-2">
                  <span className="font-medium">{mod.id}</span>
                  <Badge variant={mod.on ? "success" : "warning"}>
                    {intl.formatMessage(
                      mod.on ? m("migration.plan.moduleOn") : m("migration.plan.moduleOff"),
                    )}
                  </Badge>
                  <span className="text-muted-foreground text-sm">
                    {list(mod.types).join(", ")}
                  </span>
                </li>
              ))}
            </ul>
          </CardContent>
        </Card>
      ) : null}
      {htaccess.map(([key, result]) => (
        <Card key={key}>
          <CardHeader>
            <CardTitle>
              {intl.formatMessage(m("migration.plan.htaccess"), {
                site: key.replace(/^site:/, ""),
              })}
            </CardTitle>
          </CardHeader>
          <CardContent>
            <Table>
              <TableBody>
                {list(result.lines).map((l) => (
                  <TableRow key={`${l.file}:${l.line}`}>
                    <TableCell className="text-muted-foreground text-sm">{`${l.file}:${l.line}`}</TableCell>
                    <TableCell>
                      <code className="break-all font-mono text-sm">{l.text}</code>
                    </TableCell>
                    <TableCell>
                      <Badge variant={l.outcome === "apache" ? "warning" : "neutral"}>
                        {intl.formatMessage(outcomeWords[l.outcome])}
                      </Badge>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </CardContent>
        </Card>
      ))}
    </div>
  );
}

interface SiteDraft {
  use: boolean;
  domain: string;
  root: string;
  runtime: string;
}

const runtimes = ["php", "static", "node", "python", "ruby"] as const;

const runtimeWords = {
  php: m("migration.runtime.php"),
  static: m("migration.runtime.static"),
  node: m("migration.runtime.node"),
  python: m("migration.runtime.python"),
  ruby: m("migration.runtime.ruby"),
} as const;

/** The mapping of a server that is no panel: what becomes sites, databases and mailboxes. */
export function MappingPanel({ mig, kind, change, editable }: PanelProps) {
  const intl = useIntl();
  const format = useFormat();
  const ids = useId();
  const discovery = mig.status?.discovery;
  const mapping: Mapping = mig.spec.mapping ?? {};
  const [account, setAccount] = useState(mapping.account ?? "");
  const [email, setEmail] = useState(mapping.email ?? "");
  const [sites, setSites] = useState<Record<string, SiteDraft>>(() => {
    const out: Record<string, SiteDraft> = {};
    for (const d of list(discovery?.directories)) {
      const mapped = list(mapping.sites).find((s) => s.path === d.path);
      out[d.path] = {
        use: Boolean(mapped),
        domain: mapped?.domain ?? d.domain ?? "",
        root: mapped?.root ?? d.root ?? "",
        runtime: mapped?.runtime ?? d.runtime ?? "php",
      };
    }
    return out;
  });
  const [databases, setDatabases] = useState<Record<string, boolean>>(() =>
    Object.fromEntries(list(mapping.databases).map((d) => [`${d.engine}/${d.name}`, true])),
  );
  const [mailboxes, setMailboxes] = useState(() =>
    list(mapping.mailboxes)
      .map((mb) => mb.address)
      .join("\n"),
  );
  const [imapHost, setImapHost] = useState(mig.spec.settings.mail?.host ?? "");
  const [imapPort, setImapPort] = useState(
    mig.spec.settings.mail?.port ? String(mig.spec.settings.mail.port) : "",
  );
  const [starttls, setStarttls] = useState(mig.spec.settings.mail?.starttls === true);
  if (!discovery) {
    return <EmptyState className="mt-4" title={intl.formatMessage(m("migration.mapping.empty"))} />;
  }
  const save = (event: FormEvent) => {
    event.preventDefault();
    const passwords: Record<string, string> = {};
    const boxes: { address: string }[] = [];
    for (const line of mailboxes.split("\n")) {
      const [address, ...rest] = line.trim().split(/\s+/);
      if (!address) {
        continue;
      }
      boxes.push({ address: address.toLowerCase() });
      const pw = rest.join(" ");
      if (pw) {
        passwords[address.toLowerCase()] = pw;
      }
    }
    const next: Mapping = {
      ...(account.trim() ? { account: account.trim() } : {}),
      ...(email.trim() ? { email: email.trim() } : {}),
      sites: Object.entries(sites)
        .filter(([, s]) => s.use && s.domain.trim() !== "")
        .map(([path, s]) => ({
          path,
          domain: s.domain.trim().toLowerCase(),
          runtime: s.runtime as (typeof runtimes)[number],
          ...(s.root.trim() ? { root: s.root.trim() } : {}),
        })),
      databases: list(discovery.databases)
        .filter((d) => databases[`${d.engine}/${d.name}`])
        .map((d) => ({ engine: d.engine as "mariadb" | "mysql" | "postgresql", name: d.name })),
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
      { title: intl.formatMessage(m("migration.mapping.change")) },
      kind,
      mig,
      { ...mig.spec, settings, mapping: next },
      secrets,
    );
  };
  return (
    <form className="mt-4 flex flex-col gap-6" onSubmit={save}>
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
        <Field label={intl.formatMessage(m("migration.mapping.email"))}>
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
        <CardContent>
          <Table>
            <TableHeader>
              <TableRow>
                <TableHead>{intl.formatMessage(m("migration.mapping.column.use"))}</TableHead>
                <TableHead>{intl.formatMessage(m("migration.mapping.column.path"))}</TableHead>
                <TableHead>{intl.formatMessage(m("migration.mapping.column.domain"))}</TableHead>
                <TableHead>{intl.formatMessage(m("migration.mapping.column.root"))}</TableHead>
                <TableHead>{intl.formatMessage(m("migration.mapping.column.runtime"))}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {list(discovery.directories).map((d) => {
                const s = sites[d.path] ?? { use: false, domain: "", root: "", runtime: "php" };
                const set = (next: Partial<SiteDraft>) =>
                  setSites((all) => ({ ...all, [d.path]: { ...s, ...next } }));
                return (
                  <TableRow key={d.path}>
                    <TableCell>
                      <Checkbox
                        checked={s.use}
                        disabled={!editable}
                        aria-label={intl.formatMessage(m("migration.mapping.column.use"))}
                        onCheckedChange={(v) => set({ use: v === true })}
                      />
                    </TableCell>
                    <TableCell>
                      <code className="font-mono text-sm">{d.path}</code>
                      {d.sizeBytes ? (
                        <span className="ms-2 text-muted-foreground text-sm">
                          {format.bytes(d.sizeBytes)}
                        </span>
                      ) : null}
                    </TableCell>
                    <TableCell>
                      <Input
                        value={s.domain}
                        disabled={!editable || !s.use}
                        aria-label={intl.formatMessage(m("migration.mapping.column.domain"))}
                        onChange={(e) => set({ domain: e.target.value })}
                      />
                    </TableCell>
                    <TableCell>
                      <Input
                        value={s.root}
                        disabled={!editable || !s.use}
                        aria-label={intl.formatMessage(m("migration.mapping.column.root"))}
                        onChange={(e) => set({ root: e.target.value })}
                        className="max-w-32"
                      />
                    </TableCell>
                    <TableCell>
                      <Select
                        value={s.runtime}
                        disabled={!editable || !s.use}
                        onValueChange={(runtime) => set({ runtime })}
                      >
                        <SelectTrigger
                          aria-label={intl.formatMessage(m("migration.mapping.column.runtime"))}
                          className="w-36"
                        >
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
                    </TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        </CardContent>
      </Card>
      {list(discovery.databases).length > 0 ? (
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("migration.mapping.databases"))}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-2">
            {list(discovery.databases).map((d) => {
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
          <Field
            label={intl.formatMessage(m("migration.mapping.mailboxes"))}
            description={intl.formatMessage(m("migration.mapping.mailboxesDescription"))}
          >
            <Textarea
              value={mailboxes}
              disabled={!editable}
              rows={5}
              className="font-mono"
              spellCheck={false}
              onChange={(e) => setMailboxes(e.target.value)}
            />
          </Field>
        </CardContent>
      </Card>
      {editable ? (
        <Button type="submit" className="self-start" disabled={change.busy}>
          {intl.formatMessage(m("migration.mapping.save"))}
        </Button>
      ) : null}
    </form>
  );
}

const importWords = {
  applying: m("migration.import.state.applying"),
  loading: m("migration.import.state.loading"),
  loaded: m("migration.import.state.loaded"),
  failed: m("migration.import.state.failed"),
  rolled_back: m("migration.import.state.rolled_back"),
} as const;

/** The copies of what comes over, and the imports made from them. */
export function CopiesPanel({ mig }: { mig: Migration }) {
  const intl = useIntl();
  const format = useFormat();
  const transfers = list(mig.status?.transfers);
  const imports = list(mig.status?.imports);
  return (
    <div className="mt-4 flex flex-col gap-6">
      {transfers.length === 0 ? (
        <EmptyState title={intl.formatMessage(m("migration.copies.empty"))} />
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(m("migration.copies.column.item"))}</TableHead>
              <TableHead>{intl.formatMessage(m("migration.copies.column.data"))}</TableHead>
              <TableHead>{intl.formatMessage(m("migration.copies.column.size"))}</TableHead>
              <TableHead>{intl.formatMessage(m("migration.copies.column.copied"))}</TableHead>
              <TableHead>{intl.formatMessage(m("migration.copies.column.when"))}</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {transfers.map((t) => (
              <TableRow key={`${t.item} ${t.data}`}>
                <TableCell className="font-medium">{t.item}</TableCell>
                <TableCell>{`${t.data} · ${t.method}`}</TableCell>
                <TableCell>{t.sizeBytes ? format.bytes(t.sizeBytes) : ""}</TableCell>
                <TableCell>
                  {t.error ? (
                    <span className="text-danger">
                      {intl.formatMessage(m("migration.copies.failed"), { error: t.error })}
                    </span>
                  ) : (
                    intl.formatNumber(t.copied ?? 0)
                  )}
                </TableCell>
                <TableCell>{t.syncedAt ? format.dateTime(new Date(t.syncedAt)) : ""}</TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
      {imports.length > 0 ? (
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("migration.copies.imports"))}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            {imports.map((r) => (
              <div key={r.changeSet} className="flex flex-col gap-1">
                <div className="flex flex-wrap items-center gap-2">
                  <Badge
                    variant={
                      r.state === "loaded" ? "success" : r.state === "failed" ? "danger" : "neutral"
                    }
                  >
                    {intl.formatMessage(importWords[r.state])}
                  </Badge>
                  <span>
                    {intl.formatMessage(m("migration.copies.importAccounts"), {
                      count: Object.keys(r.accounts ?? {}).length,
                    })}
                  </span>
                  <span className="text-muted-foreground text-sm">
                    {format.dateTime(new Date(r.at))}
                  </span>
                </div>
                {r.error ? <p className="text-danger text-sm">{r.error}</p> : null}
                {list(r.skipped).map((s) => (
                  <p key={s.key} className="text-muted-foreground text-sm">
                    {intl.formatMessage(m("migration.copies.skipped"), {
                      key: s.key,
                      reason: s.reason,
                    })}
                  </p>
                ))}
              </div>
            ))}
          </CardContent>
        </Card>
      ) : null}
    </div>
  );
}

/** Where each imported site can be seen before its domain moves. */
export function PreviewsPanel({ mig }: { mig: Migration }) {
  const intl = useIntl();
  const previews = list(mig.status?.previews);
  if (previews.length === 0) {
    return (
      <EmptyState className="mt-4" title={intl.formatMessage(m("migration.previews.empty"))} />
    );
  }
  return (
    <div className="mt-4 flex flex-col gap-4">
      <p className="max-w-prose text-muted-foreground">
        {intl.formatMessage(m("migration.previews.description"))}
      </p>
      <ul className="flex flex-col gap-2">
        {previews.map((p) => (
          <li key={p.item} className="flex flex-wrap items-center gap-3">
            <span className="font-medium">{p.domain}</span>
            <a
              href={p.url}
              target="_blank"
              rel="noreferrer noopener"
              className="inline-flex items-center gap-1 text-primary underline-offset-4 hover:underline"
            >
              {p.url.replace(/^https:\/\//, "")}
              <ExternalLink aria-hidden="true" className="size-4" />
              <span className="sr-only">
                {intl.formatMessage(m("migration.previews.open"), { domain: p.domain })}
              </span>
            </a>
          </li>
        ))}
      </ul>
    </div>
  );
}

/** How the switch goes, and what it did. */
export function SwitchPanel({ mig, kind, change, editable }: PanelProps) {
  const intl = useIntl();
  const format = useFormat();
  const ids = useId();
  const cutover = mig.status?.cutover;
  const [ttl, setTtl] = useState(String(mig.spec.cutover?.ttl ?? ""));
  const [updateSource, setUpdateSource] = useState(mig.spec.cutover?.updateSource === true);
  const [finalSync, setFinalSync] = useState(true);
  const stage = mig.status?.stage ?? "new";
  const imported = stage === "imported" || stage === "cutover";
  const busy = Boolean(mig.status?.job) || change.busy;
  const save = (event: FormEvent) => {
    event.preventDefault();
    const seconds = Number.parseInt(ttl, 10) || 0;
    change.update({ title: intl.formatMessage(m("migration.switch.change")) }, kind, mig, {
      ...mig.spec,
      cutover: {
        ...(seconds > 0 ? { ttl: seconds } : {}),
        ...(updateSource ? { updateSource: true } : {}),
      },
    });
  };
  return (
    <div className="mt-4 flex flex-col gap-6">
      <p className="max-w-prose text-muted-foreground">
        {intl.formatMessage(m("migration.switch.description"))}
      </p>
      <form onSubmit={save} className="flex flex-col gap-4">
        <Field label={intl.formatMessage(m("migration.switch.ttl"))}>
          <Input
            value={ttl}
            disabled={!editable}
            inputMode="numeric"
            placeholder="300"
            className="max-w-32"
            onChange={(e) => setTtl(e.target.value)}
          />
        </Field>
        <div className="flex items-start gap-2">
          <Switch
            id={`${ids}-source`}
            checked={updateSource}
            disabled={!editable}
            onCheckedChange={setUpdateSource}
          />
          <Label htmlFor={`${ids}-source`} className="flex flex-col items-start gap-0.5">
            <span>{intl.formatMessage(m("migration.switch.updateSource"))}</span>
            <span className="font-normal text-muted-foreground text-sm">
              {intl.formatMessage(m("migration.switch.updateSourceDescription"))}
            </span>
          </Label>
        </div>
        {editable ? (
          <Button type="submit" variant="outline" className="self-start" disabled={change.busy}>
            {intl.formatMessage(m("migration.switch.save"))}
          </Button>
        ) : null}
      </form>
      {cutover?.ttlLoweredAt ? (
        <Alert tone="info">
          {intl.formatMessage(m("migration.switch.lowered"), {
            time: format.dateTime(new Date(cutover.ttlLoweredAt)),
            wait: format.dateTime(new Date(cutover.waitUntil ?? cutover.ttlLoweredAt)),
          })}
        </Alert>
      ) : null}
      {mig.status?.cutoverAt ? (
        <Alert tone="success">
          {intl.formatMessage(m("migration.switch.done"), {
            time: format.dateTime(new Date(mig.status.cutoverAt)),
          })}
        </Alert>
      ) : null}
      {editable && imported ? (
        <div className="flex flex-col gap-3">
          <div className="flex items-center gap-2">
            <Checkbox
              id={`${ids}-final`}
              checked={finalSync}
              onCheckedChange={(v) => setFinalSync(v === true)}
            />
            <Label htmlFor={`${ids}-final`}>
              {intl.formatMessage(m("migration.switch.finalSync"))}
            </Label>
          </div>
          <div className="flex flex-wrap gap-2">
            <Button
              variant="outline"
              disabled={busy}
              onClick={() =>
                change.action(
                  { title: intl.formatMessage(m("migration.switch.prepare")) },
                  kind,
                  mig,
                  "prepare_cutover",
                )
              }
            >
              {intl.formatMessage(m("migration.switch.prepare"))}
            </Button>
            <Button
              variant="outline"
              disabled={busy}
              onClick={() =>
                change.action(
                  { title: intl.formatMessage(m("migration.switch.go")) },
                  kind,
                  mig,
                  "cutover",
                  finalSync ? { finalSync: true } : {},
                )
              }
            >
              {intl.formatMessage(m("migration.switch.go"))}
            </Button>
            <Button
              variant="outline"
              disabled={busy}
              onClick={() =>
                change.action(
                  { title: intl.formatMessage(m("migration.switch.catchUp")) },
                  kind,
                  mig,
                  "catch_up",
                )
              }
            >
              {intl.formatMessage(m("migration.switch.catchUp"))}
            </Button>
          </div>
        </div>
      ) : null}
      {cutover?.catchUps ? (
        <p className="text-muted-foreground">
          {intl.formatMessage(m("migration.switch.caughtUp"), {
            count: cutover.catchUps,
            time: format.dateTime(new Date(cutover.lastCatchUp ?? Date.now())),
            messages: cutover.mailCopied ?? 0,
          })}
        </p>
      ) : null}
      {list(cutover?.sourceZones).length > 0 ? (
        <p className="text-muted-foreground">
          {intl.formatMessage(m("migration.switch.sourceZones"), {
            zones: list(cutover?.sourceZones).join(", "),
          })}
        </p>
      ) : null}
      {list(cutover?.nameservers).length > 0 ? (
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("migration.switch.nameservers"))}</CardTitle>
          </CardHeader>
          <CardContent>
            <ul className="flex flex-col gap-1 font-mono text-sm">
              {list(cutover?.nameservers).map((ns) => (
                <li key={ns}>{ns}</li>
              ))}
            </ul>
          </CardContent>
        </Card>
      ) : null}
      {list(cutover?.manual).length > 0 ? (
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("migration.switch.manual"))}</CardTitle>
          </CardHeader>
          <CardContent>
            <Table>
              <TableHeader>
                <TableRow>
                  <TableHead>{intl.formatMessage(m("migration.switch.column.name"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("migration.switch.column.type"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("migration.switch.column.value"))}</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {list(cutover?.manual).map((r) => (
                  <TableRow key={`${r.name} ${r.type} ${r.value}`}>
                    <TableCell className="font-mono text-sm">{r.name}</TableCell>
                    <TableCell>{r.type}</TableCell>
                    <TableCell className="font-mono text-sm">{r.value}</TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </CardContent>
        </Card>
      ) : null}
    </div>
  );
}
