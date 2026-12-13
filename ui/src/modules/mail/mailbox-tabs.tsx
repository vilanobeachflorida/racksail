import { useQuery } from "@tanstack/react-query";
import { Download, ExternalLink, KeyRound, Plus, RotateCw, Trash2 } from "lucide-react";
import { type FormEvent, type ReactNode, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { createResource } from "@/app/screens/resources/api";
import type { Resource } from "@/app/screens/resources/kinds";
import { PhaseBadge } from "@/app/screens/resources/values";
import { Button } from "@/design/components/ui/button";
import { Checkbox } from "@/design/components/ui/choice";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/design/components/ui/dialog";
import { Alert, Badge } from "@/design/components/ui/display";
import { Label } from "@/design/components/ui/field";
import { Input } from "@/design/components/ui/input";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { toast } from "@/design/components/ui/toaster";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { useFormat } from "@/lib/format";
import {
  appleProfile,
  getClientSetup,
  getSieve,
  type ImportSpec,
  kinds,
  type MailAppPassword,
  type MailImport,
  type MailMailbox,
  mailboxQuery,
  openWebmail,
  postToWebmail,
  saveBlob,
} from "./api";
import { AutoresponderForm, fromLocalInput } from "./autoresponder";
import { ChoiceField, ListField, makePassword, PasswordField, TextField } from "./forms";
import { useAppPasswords, useAutoresponders, useImports } from "./hooks";
import { t } from "./messages";
import { CopyButton, phaseOf, Section, Usage, useKind, useMailActions, useMailFlow } from "./parts";

/** A term and what it is set to. */
function Setting({ term, children }: { term: string; children: ReactNode }) {
  return (
    <div className="flex flex-col gap-0.5 sm:flex-row sm:gap-4">
      <dt className="text-muted-foreground text-sm sm:w-56 sm:shrink-0">{term}</dt>
      <dd className="min-w-0 break-words text-sm">{children}</dd>
    </div>
  );
}

/** What a mailbox is set to, and how much it keeps. */
export function MailboxOverview({ mailbox }: { mailbox: MailMailbox }) {
  const intl = useIntl();
  const f = useFormat();
  const s = mailbox.spec;
  const st = mailbox.status;
  return (
    <Section title={intl.formatMessage(t("mail.mailbox.settings"))}>
      <dl className="flex flex-col gap-2">
        <Setting term={intl.formatMessage(t("mail.mailbox.usage"))}>
          <Usage used={st?.usedBytes ?? 0} quota={st?.quotaBytes ?? 0} />
        </Setting>
        <Setting term={intl.formatMessage(t("mail.mailbox.quota"))}>
          {s.noQuota
            ? intl.formatMessage(t("mail.common.noQuota"))
            : s.quotaMB
              ? f.bytes(s.quotaMB * 1024 * 1024, { binary: true })
              : intl.formatMessage(t("mail.mailbox.quotaDomain"))}
        </Setting>
        <Setting term={intl.formatMessage(t("mail.mailbox.lastLogin"))}>
          {st?.lastLogin ? (
            <time dateTime={st.lastLogin}>{f.dateTime(new Date(st.lastLogin))}</time>
          ) : (
            intl.formatMessage(t("mail.mailboxes.never"))
          )}
        </Setting>
        <Setting term={intl.formatMessage(t("mail.mailbox.forward"))}>
          {(s.forwardTo ?? []).length > 0
            ? intl.formatMessage(
                s.keepCopy === "no" ? t("mail.mailbox.forwardOnly") : t("mail.mailbox.forwardCopy"),
                {
                  addresses: (s.forwardTo ?? []).join(", "),
                },
              )
            : intl.formatMessage(t("mail.mailbox.forwardNone"))}
        </Setting>
        <Setting term={intl.formatMessage(t("mail.mailbox.spam"))}>
          {s.spam?.filter === "off"
            ? intl.formatMessage(t("mail.mailbox.spamOff"))
            : s.spam?.junkScore || s.spam?.quarantineScore
              ? intl.formatMessage(t("mail.mailbox.spamOwn"), {
                  junk: s.spam.junkScore ? String(s.spam.junkScore) : "server",
                  quarantine: s.spam.quarantineScore ? String(s.spam.quarantineScore) : "server",
                })
              : intl.formatMessage(t("mail.mailbox.spamOn"))}
        </Setting>
        <Setting term={intl.formatMessage(t("mail.mailbox.sendLimit"))}>
          {s.sendPerHour
            ? intl.formatMessage(t("mail.common.perHour"), { count: s.sendPerHour })
            : intl.formatMessage(t("mail.mailbox.sendLimitDefault"))}
        </Setting>
      </dl>
    </Section>
  );
}

/** A mailbox's automatic reply, its own or a new one. */
export function MailboxReply({ mailbox }: { mailbox: MailMailbox }) {
  const responders = useAutoresponders(mailboxQuery(mailbox));
  if (responders.isPending) {
    return <Skeleton className="h-48 w-full" />;
  }
  const responder = (responders.data ?? [])[0];
  return <AutoresponderForm key={responder?.id ?? "new"} mailbox={mailbox} responder={responder} />;
}

const services = ["smtp", "imap", "pop", "sieve", "http"] as const;

/** A new app password: what it is for, what it may reach, and until when. */
function NewAppPassword({ mailbox, onClose }: { mailbox: MailMailbox; onClose: () => void }) {
  const intl = useIntl();
  const api = useApi();
  const kind = useKind(kinds.appPassword);
  const [name, setName] = useState("");
  const [allowed, setAllowed] = useState<string[]>([]);
  const [expires, setExpires] = useState("");
  const [password] = useState(() => makePassword());
  const [made, setMade] = useState(false);
  const flow = useMailFlow({ onApplied: () => setMade(true) });
  const p = flow.problems;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!kind) {
      return;
    }
    const until = fromLocalInput(expires);
    const spec = {
      mailbox: mailbox.id,
      name: name.trim(),
      ...(allowed.length > 0 ? { services: allowed } : {}),
      ...(until ? { expires: until } : {}),
    };
    void flow.preview(intl.formatMessage(t("mail.apps.review"), { name: spec.name }), {
      carriesSecrets: true,
      send: (options) =>
        createResource(api, kind, { spec, scope: mailbox.scope, secrets: { password } }, options),
    });
  };
  return (
    <>
      <Dialog open onOpenChange={(open) => !open && onClose()}>
        <DialogContent className="max-w-xl">
          <DialogHeader>
            <DialogTitle>{intl.formatMessage(t("mail.apps.new"))}</DialogTitle>
            <DialogDescription>
              {intl.formatMessage(t("mail.apps.newHelp"), { address: mailbox.spec.address })}
            </DialogDescription>
          </DialogHeader>
          {made ? (
            <div className="flex flex-col gap-3">
              <Alert tone="success" title={intl.formatMessage(t("mail.apps.made"))}>
                {intl.formatMessage(t("mail.apps.madeHelp"))}
              </Alert>
              <div className="flex items-center gap-2 rounded-md border border-border bg-surface-sunken p-3">
                <code className="flex-1 break-all font-mono text-sm">{password}</code>
                <CopyButton value={password} label={intl.formatMessage(t("mail.apps.copy"))} />
              </div>
              <DialogFooter>
                <Button onClick={onClose}>{intl.formatMessage(t("mail.apps.done"))}</Button>
              </DialogFooter>
            </div>
          ) : (
            <form onSubmit={submit} className="flex flex-col gap-4" noValidate>
              <TextField
                label={intl.formatMessage(t("mail.apps.name"))}
                description={intl.formatMessage(t("mail.apps.nameHelp"))}
                value={name}
                onChange={setName}
                error={p.name}
                required
              />
              <fieldset className="flex flex-col gap-2">
                <legend className="mb-1 font-medium text-sm">
                  {intl.formatMessage(t("mail.apps.services"))}
                </legend>
                <p className="text-muted-foreground text-xs">
                  {intl.formatMessage(t("mail.apps.servicesHelp"))}
                </p>
                <div className="flex flex-wrap gap-4">
                  {services.map((s) => (
                    <div key={s} className="flex items-center gap-2">
                      <Checkbox
                        id={`mail-app-${s}`}
                        checked={allowed.includes(s)}
                        onCheckedChange={(on) =>
                          setAllowed(on === true ? [...allowed, s] : allowed.filter((x) => x !== s))
                        }
                      />
                      <Label htmlFor={`mail-app-${s}`}>
                        {intl.formatMessage(t("mail.apps.service"), { service: s })}
                      </Label>
                    </div>
                  ))}
                </div>
              </fieldset>
              <div className="flex flex-col gap-1.5">
                <Label htmlFor="mail-app-expires">
                  {intl.formatMessage(t("mail.apps.expires"))}
                </Label>
                <p className="text-muted-foreground text-xs">
                  {intl.formatMessage(t("mail.apps.expiresHelp"))}
                </p>
                <Input
                  id="mail-app-expires"
                  type="datetime-local"
                  value={expires}
                  onChange={(e) => setExpires(e.target.value)}
                  className="max-w-xs"
                />
                {p.expires ? (
                  <p className="text-danger text-xs" role="alert">
                    {p.expires}
                  </p>
                ) : null}
              </div>
              <DialogFooter>
                <Button type="button" variant="outline" onClick={onClose}>
                  {intl.formatMessage(t("mail.form.cancel"))}
                </Button>
                <Button type="submit" busy={flow.busy} disabled={!kind}>
                  {intl.formatMessage(t("mail.form.review"))}
                </Button>
              </DialogFooter>
            </form>
          )}
        </DialogContent>
      </Dialog>
      {flow.dialog}
    </>
  );
}

/** A mailbox's app passwords, each for one device or app, and a way to make another. */
export function AppPasswords({ mailbox }: { mailbox: MailMailbox }) {
  const intl = useIntl();
  const f = useFormat();
  const allowed = usePermission();
  const list = useAppPasswords(mailboxQuery(mailbox));
  const actions = useMailActions();
  const [adding, setAdding] = useState(false);
  const rows: MailAppPassword[] = list.data ?? [];
  return (
    <div className="flex flex-col gap-4">
      <p className="text-muted-foreground text-sm">
        {intl.formatMessage(t("mail.apps.description"))}
      </p>
      {allowed(`${kinds.appPassword}.create`) ? (
        <Button aria-haspopup="dialog" className="self-start" onClick={() => setAdding(true)}>
          <Plus aria-hidden="true" />
          {intl.formatMessage(t("mail.apps.new"))}
        </Button>
      ) : null}
      {list.isPending ? (
        <Skeleton className="h-24 w-full" />
      ) : list.isError ? (
        <ErrorState
          title={intl.formatMessage(t("mail.apps.loadFailed"))}
          error={list.error}
          onRetry={() => void list.refetch()}
        />
      ) : rows.length === 0 ? (
        <EmptyState
          icon={KeyRound}
          title={intl.formatMessage(t("mail.apps.empty"))}
          description={intl.formatMessage(t("mail.apps.emptyHelp"))}
        />
      ) : (
        <Table aria-label={intl.formatMessage(t("mail.apps.title"))}>
          <TableHeader>
            <TableRow>
              <TableHead>{intl.formatMessage(t("mail.apps.name"))}</TableHead>
              <TableHead>{intl.formatMessage(t("mail.apps.services"))}</TableHead>
              <TableHead>{intl.formatMessage(t("mail.apps.expires"))}</TableHead>
              <TableHead>{intl.formatMessage(t("mail.apps.lastUsed"))}</TableHead>
              <TableHead>
                <span className="sr-only">{intl.formatMessage(t("mail.common.actions"))}</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {rows.map((a) => (
              <TableRow key={a.id}>
                <TableCell className="font-medium">{a.spec.name}</TableCell>
                <TableCell className="text-sm">
                  {(a.spec.services ?? []).length > 0 ? (
                    <span className="flex flex-wrap gap-1">
                      {(a.spec.services ?? []).map((s) => (
                        <Badge key={s} variant="outline">
                          {intl.formatMessage(t("mail.apps.service"), { service: s })}
                        </Badge>
                      ))}
                    </span>
                  ) : (
                    intl.formatMessage(t("mail.apps.allServices"))
                  )}
                </TableCell>
                <TableCell className="text-sm">
                  {a.spec.expires ? (
                    <time dateTime={a.spec.expires}>{f.dateTime(new Date(a.spec.expires))}</time>
                  ) : (
                    intl.formatMessage(t("mail.apps.never"))
                  )}
                </TableCell>
                <TableCell className="text-sm">
                  {a.status?.lastUsed ? (
                    <time
                      dateTime={a.status.lastUsed}
                      title={f.dateTime(new Date(a.status.lastUsed))}
                    >
                      {f.relative(new Date(a.status.lastUsed))}
                    </time>
                  ) : (
                    intl.formatMessage(t("mail.mailboxes.never"))
                  )}
                </TableCell>
                <TableCell className="text-end">
                  {allowed(`${kinds.appPassword}.delete`) ? (
                    <Button
                      size="sm"
                      variant="ghost"
                      aria-label={intl.formatMessage(t("mail.apps.revoke"), { name: a.spec.name })}
                      onClick={() => actions.launch(kinds.appPassword, a as unknown as Resource)}
                    >
                      <Trash2 aria-hidden="true" />
                    </Button>
                  ) : null}
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
      {adding ? <NewAppPassword mailbox={mailbox} onClose={() => setAdding(false)} /> : null}
      {actions.dialog}
    </div>
  );
}

/** How mail apps reach a mailbox, for those that don't set themselves up. */
export function MailApps({ mailbox }: { mailbox: MailMailbox }) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const setup = useQuery({
    queryKey: ["mail", "setup", mailbox.id],
    queryFn: () => getClientSetup(api, mailbox.id),
  });
  const [busy, setBusy] = useState<"" | "profile" | "webmail">("");
  const profile = async () => {
    setBusy("profile");
    try {
      const blob = await appleProfile(api, mailbox.id);
      saveBlob(blob, `${mailbox.spec.address.replace("@", "-at-")}.mobileconfig`);
    } catch (error) {
      toast.error(errorMessage(intl, error));
    } finally {
      setBusy("");
    }
  };
  const webmail = async () => {
    setBusy("webmail");
    try {
      postToWebmail(await openWebmail(api, mailbox.id));
    } catch (error) {
      toast.error(errorMessage(intl, error));
    } finally {
      setBusy("");
    }
  };
  if (setup.isPending) {
    return <Skeleton className="h-48 w-full" />;
  }
  if (setup.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(t("mail.setup.loadFailed"))}
        error={setup.error}
        onRetry={() => void setup.refetch()}
      />
    );
  }
  const s = setup.data;
  const servers = [...(s.incoming ?? []), ...(s.outgoing ?? []), s.sieve];
  return (
    <div className="flex flex-col gap-4">
      <p className="text-muted-foreground text-sm">
        {intl.formatMessage(t("mail.setup.description"))}
      </p>
      <div className="flex flex-wrap gap-2">
        <Button variant="outline" onClick={() => void profile()} busy={busy === "profile"}>
          <Download aria-hidden="true" />
          {intl.formatMessage(t("mail.setup.profile"))}
        </Button>
        {s.webmail && allowed(`${kinds.mailbox}.update`) ? (
          <Button variant="outline" onClick={() => void webmail()} busy={busy === "webmail"}>
            <ExternalLink aria-hidden="true" />
            {intl.formatMessage(t("mail.setup.webmail"))}
          </Button>
        ) : null}
      </div>
      <Table aria-label={intl.formatMessage(t("mail.setup.servers"))}>
        <TableHeader>
          <TableRow>
            <TableHead>{intl.formatMessage(t("mail.setup.protocol"))}</TableHead>
            <TableHead>{intl.formatMessage(t("mail.setup.server"))}</TableHead>
            <TableHead className="text-end">{intl.formatMessage(t("mail.setup.port"))}</TableHead>
            <TableHead>{intl.formatMessage(t("mail.setup.security"))}</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {servers.map((x, i) => (
            // biome-ignore lint/suspicious/noArrayIndexKey: the servers are the setup's, in its order, which doesn't change while they show
            <TableRow key={i}>
              <TableCell>
                {intl.formatMessage(t("mail.setup.protocolName"), { protocol: x.protocol })}
              </TableCell>
              <TableCell className="break-all font-mono text-xs">{x.host}</TableCell>
              <TableCell className="text-end tabular-nums">{x.port}</TableCell>
              <TableCell>
                {intl.formatMessage(t("mail.setup.securityName"), { security: x.security })}
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
      <dl className="flex flex-col gap-2">
        <Setting term={intl.formatMessage(t("mail.setup.username"))}>
          <span className="inline-flex items-center gap-1 font-mono text-xs">
            {s.username}
            <CopyButton
              value={s.username}
              label={intl.formatMessage(t("mail.setup.copyUsername"))}
            />
          </span>
        </Setting>
        <Setting term={intl.formatMessage(t("mail.setup.password"))}>
          {intl.formatMessage(t("mail.setup.passwordHelp"))}
        </Setting>
        {s.autoconfig ? (
          <Setting term={intl.formatMessage(t("mail.setup.autoconfig"))}>
            <span className="break-all font-mono text-xs">{s.autoconfig}</span>
          </Setting>
        ) : null}
        {s.autodiscover ? (
          <Setting term={intl.formatMessage(t("mail.setup.autodiscover"))}>
            <span className="break-all font-mono text-xs">{s.autodiscover}</span>
          </Setting>
        ) : null}
        {s.jmap ? (
          <Setting term={intl.formatMessage(t("mail.setup.jmap"))}>
            <span className="break-all font-mono text-xs">{s.jmap}</span>
          </Setting>
        ) : null}
        {s.webmail ? (
          <Setting term={intl.formatMessage(t("mail.setup.webmailAt"))}>
            <span className="break-all font-mono text-xs">{s.webmail}</span>
          </Setting>
        ) : null}
      </dl>
    </div>
  );
}

/** The Sieve scripts a mailbox runs, as the server has them. */
export function SieveScripts({ mailbox }: { mailbox: MailMailbox }) {
  const intl = useIntl();
  const api = useApi();
  const sieve = useQuery({
    queryKey: ["mail", "sieve", mailbox.id],
    queryFn: () => getSieve(api, mailbox.id),
  });
  if (sieve.isPending) {
    return <Skeleton className="h-48 w-full" />;
  }
  if (sieve.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(t("mail.sieve.loadFailed"))}
        error={sieve.error}
        onRetry={() => void sieve.refetch()}
      />
    );
  }
  const view = sieve.data;
  const scripts = view.scripts ?? [];
  return (
    <div className="flex flex-col gap-4">
      <p className="text-muted-foreground text-sm">
        {intl.formatMessage(t("mail.sieve.description"))}
      </p>
      {scripts.length === 0 ? (
        <p className="text-sm">{intl.formatMessage(t("mail.sieve.empty"))}</p>
      ) : (
        <ul className="flex flex-wrap gap-2">
          {scripts.map((s) => (
            <li key={s.name}>
              <Badge variant={s.active ? "accent" : "outline"}>
                {s.active ? intl.formatMessage(t("mail.sieve.runs"), { name: s.name }) : s.name}
              </Badge>
            </li>
          ))}
        </ul>
      )}
      {view.active ? (
        <section className="flex flex-col gap-1">
          <h3 className="font-medium text-sm">{intl.formatMessage(t("mail.sieve.active"))}</h3>
          <pre className="max-h-96 overflow-auto whitespace-pre rounded-md bg-surface-sunken p-3 font-mono text-xs">
            {view.active}
          </pre>
        </section>
      ) : null}
    </div>
  );
}

/** A copy of mail into a mailbox: from another server over IMAP, or from Maildir folders. */
function NewImport({ mailbox, onClose }: { mailbox: MailMailbox; onClose: () => void }) {
  const intl = useIntl();
  const api = useApi();
  const kind = useKind(kinds.import);
  const [source, setSource] = useState<"imap" | "maildir">("imap");
  const [host, setHost] = useState("");
  const [port, setPort] = useState("993");
  const [security, setSecurity] = useState<"tls" | "starttls">("tls");
  const [username, setUsername] = useState(mailbox.spec.address);
  const [password, setPassword] = useState("");
  const [insecure, setInsecure] = useState(false);
  const [privateNetwork, setPrivateNetwork] = useState(false);
  const allowed = usePermission();
  const mayReachPrivate = allowed(`${kinds.server}.update`);
  const [path, setPath] = useState("");
  const [folders, setFolders] = useState<string[]>([]);
  const flow = useMailFlow({ onApplied: onClose });
  const p = flow.problems;
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!kind) {
      return;
    }
    const only = folders.map((f) => f.trim()).filter(Boolean);
    const spec: ImportSpec =
      source === "imap"
        ? {
            mailbox: mailbox.id,
            source,
            imap: {
              host: host.trim().toLowerCase(),
              port: Number(port) || 993,
              security,
              username: username.trim(),
              ...(insecure ? { insecure: true } : {}),
              ...(privateNetwork && mayReachPrivate ? { privateNetwork: true } : {}),
            },
            ...(only.length > 0 ? { folders: only } : {}),
          }
        : {
            mailbox: mailbox.id,
            source,
            path: path.trim(),
            ...(only.length > 0 ? { folders: only } : {}),
          };
    void flow.preview(
      intl.formatMessage(t("mail.imports.review"), { address: mailbox.spec.address }),
      {
        carriesSecrets: source === "imap" && password !== "",
        send: (options) =>
          createResource(
            api,
            kind,
            {
              spec,
              scope: mailbox.scope,
              ...(source === "imap" && password ? { secrets: { "imap.password": password } } : {}),
            },
            options,
          ),
      },
    );
  };
  return (
    <>
      <Dialog open onOpenChange={(open) => !open && onClose()}>
        <DialogContent className="max-w-2xl">
          <DialogHeader>
            <DialogTitle>{intl.formatMessage(t("mail.imports.new"))}</DialogTitle>
            <DialogDescription>
              {intl.formatMessage(t("mail.imports.newHelp"), { address: mailbox.spec.address })}
            </DialogDescription>
          </DialogHeader>
          <form
            onSubmit={submit}
            className="flex max-h-[70vh] flex-col gap-4 overflow-y-auto"
            noValidate
          >
            <ChoiceField
              name="mail-import-source"
              label={intl.formatMessage(t("mail.imports.source"))}
              value={source}
              onChange={setSource}
              options={[
                {
                  value: "imap",
                  label: intl.formatMessage(t("mail.imports.imap")),
                  description: intl.formatMessage(t("mail.imports.imapHelp")),
                },
                {
                  value: "maildir",
                  label: intl.formatMessage(t("mail.imports.maildir")),
                  description: intl.formatMessage(t("mail.imports.maildirHelp")),
                },
              ]}
            />
            {source === "imap" ? (
              <div className="grid gap-4 sm:grid-cols-2">
                <TextField
                  label={intl.formatMessage(t("mail.imports.host"))}
                  value={host}
                  onChange={setHost}
                  error={p["imap.host"]}
                  placeholder={intl.formatMessage(t("mail.placeholder.imapHost"))}
                  required
                />
                <TextField
                  label={intl.formatMessage(t("mail.imports.port"))}
                  value={port}
                  onChange={setPort}
                  error={p["imap.port"]}
                  inputMode="numeric"
                />
                <ChoiceField
                  name="mail-import-security"
                  label={intl.formatMessage(t("mail.imports.security"))}
                  value={security}
                  onChange={(v) => {
                    setSecurity(v);
                    setPort(v === "tls" ? "993" : "143");
                  }}
                  options={[
                    {
                      value: "tls",
                      label: intl.formatMessage(t("mail.setup.securityName"), { security: "tls" }),
                    },
                    {
                      value: "starttls",
                      label: intl.formatMessage(t("mail.setup.securityName"), {
                        security: "starttls",
                      }),
                    },
                  ]}
                />
                <div className="flex items-start gap-2 pt-6">
                  <Checkbox
                    id="mail-import-insecure"
                    checked={insecure}
                    onCheckedChange={(v) => setInsecure(v === true)}
                  />
                  <div className="flex flex-col gap-0.5">
                    <Label htmlFor="mail-import-insecure">
                      {intl.formatMessage(t("mail.imports.insecure"))}
                    </Label>
                    <p className="text-muted-foreground text-xs">
                      {intl.formatMessage(t("mail.imports.insecureHelp"))}
                    </p>
                  </div>
                </div>
                {mayReachPrivate ? (
                  <div className="flex items-start gap-2 sm:col-span-2">
                    <Checkbox
                      id="mail-import-private"
                      checked={privateNetwork}
                      onCheckedChange={(v) => setPrivateNetwork(v === true)}
                    />
                    <div className="flex flex-col gap-0.5">
                      <Label htmlFor="mail-import-private">
                        {intl.formatMessage(t("mail.imports.privateNetwork"))}
                      </Label>
                      <p className="text-muted-foreground text-xs">
                        {intl.formatMessage(t("mail.imports.privateNetworkHelp"))}
                      </p>
                    </div>
                  </div>
                ) : null}
                <TextField
                  label={intl.formatMessage(t("mail.imports.username"))}
                  value={username}
                  onChange={setUsername}
                  error={p["imap.username"]}
                  required
                />
                <PasswordField
                  label={intl.formatMessage(t("mail.imports.password"))}
                  value={password}
                  onChange={setPassword}
                  error={p["imap.password"]}
                />
              </div>
            ) : (
              <TextField
                label={intl.formatMessage(t("mail.imports.path"))}
                description={intl.formatMessage(t("mail.imports.pathHelp"))}
                value={path}
                onChange={setPath}
                error={p.path}
                placeholder={intl.formatMessage(t("mail.placeholder.maildir"))}
                mono
                required
              />
            )}
            <ListField
              label={intl.formatMessage(t("mail.imports.folders"))}
              description={intl.formatMessage(t("mail.imports.foldersHelp"))}
              values={folders}
              onChange={setFolders}
              error={p.folders}
              placeholder={intl.formatMessage(t("mail.placeholder.folder"))}
              addLabel={intl.formatMessage(t("mail.imports.addFolder"))}
              itemLabel={(n) => intl.formatMessage(t("mail.imports.folder"), { n })}
            />
            <DialogFooter>
              <Button type="button" variant="outline" onClick={onClose}>
                {intl.formatMessage(t("mail.form.cancel"))}
              </Button>
              <Button type="submit" busy={flow.busy} disabled={!kind}>
                {intl.formatMessage(t("mail.form.review"))}
              </Button>
            </DialogFooter>
          </form>
        </DialogContent>
      </Dialog>
      {flow.dialog}
    </>
  );
}

/** The copies of mail into a mailbox, how each went, and a way to copy again. */
export function Imports({ mailbox }: { mailbox: MailMailbox }) {
  const intl = useIntl();
  const f = useFormat();
  const allowed = usePermission();
  const imports = useImports(mailboxQuery(mailbox));
  const actions = useMailActions();
  const [adding, setAdding] = useState(false);
  const rows: MailImport[] = imports.data ?? [];
  return (
    <div className="flex flex-col gap-4">
      <p className="text-muted-foreground text-sm">
        {intl.formatMessage(t("mail.imports.description"))}
      </p>
      {allowed(`${kinds.import}.create`) ? (
        <Button aria-haspopup="dialog" className="self-start" onClick={() => setAdding(true)}>
          <Plus aria-hidden="true" />
          {intl.formatMessage(t("mail.imports.new"))}
        </Button>
      ) : null}
      {imports.isPending ? (
        <Skeleton className="h-24 w-full" />
      ) : imports.isError ? (
        <ErrorState
          title={intl.formatMessage(t("mail.imports.loadFailed"))}
          error={imports.error}
          onRetry={() => void imports.refetch()}
        />
      ) : rows.length === 0 ? null : (
        <ul className="flex flex-col divide-y divide-border rounded-lg border border-border bg-card">
          {rows.map((imp) => (
            <li key={imp.id} className="flex flex-wrap items-start justify-between gap-3 p-4">
              <div className="flex min-w-0 flex-1 flex-col gap-1">
                <span className="flex flex-wrap items-center gap-3">
                  <span className="break-all font-medium">
                    {imp.spec.source === "imap"
                      ? intl.formatMessage(t("mail.imports.fromHost"), {
                          host: imp.spec.imap?.host ?? "",
                          username: imp.spec.imap?.username ?? "",
                        })
                      : intl.formatMessage(t("mail.imports.fromPath"), {
                          path: imp.spec.path ?? "",
                        })}
                  </span>
                  <PhaseBadge phase={phaseOf(imp)} />
                </span>
                <span className="text-muted-foreground text-sm">
                  {imp.status?.lastRun
                    ? intl.formatMessage(t("mail.imports.last"), {
                        time: f.dateTime(new Date(imp.status.lastRun)),
                        copied: imp.status.copied ?? 0,
                        skipped: imp.status.skipped ?? 0,
                      })
                    : intl.formatMessage(t("mail.imports.notYet"))}
                </span>
                {(imp.status?.folders ?? []).some((x) => x.error) ? (
                  <ul className="text-danger text-xs">
                    {(imp.status?.folders ?? [])
                      .filter((x) => x.error)
                      .map((x) => (
                        <li key={x.name}>
                          {intl.formatMessage(t("mail.imports.folderFailed"), {
                            name: x.name,
                            error: x.error ?? "",
                          })}
                        </li>
                      ))}
                  </ul>
                ) : null}
              </div>
              <div className="flex flex-wrap gap-2">
                {allowed(`${kinds.import}.run`) ? (
                  <Button
                    size="sm"
                    variant="outline"
                    onClick={() => actions.launch(kinds.import, imp as unknown as Resource, "run")}
                  >
                    <RotateCw aria-hidden="true" />
                    {intl.formatMessage(t("mail.imports.run"))}
                  </Button>
                ) : null}
                {allowed(`${kinds.import}.delete`) ? (
                  <Button
                    size="sm"
                    variant="ghost"
                    aria-label={intl.formatMessage(t("mail.imports.remove"))}
                    onClick={() => actions.launch(kinds.import, imp as unknown as Resource)}
                  >
                    <Trash2 aria-hidden="true" />
                  </Button>
                ) : null}
              </div>
            </li>
          ))}
        </ul>
      )}
      {adding ? <NewImport mailbox={mailbox} onClose={() => setAdding(false)} /> : null}
      {actions.dialog}
    </div>
  );
}
