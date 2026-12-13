import { useSearch } from "@tanstack/react-router";
import { Download, Package, Trash2, Upload } from "lucide-react";
import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { createResource, deleteResource } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { RadioGroup, RadioGroupItem } from "@/design/components/ui/choice";
import { Alert } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input, Textarea } from "@/design/components/ui/input";
import { EmptyState, type Status, StatusDot } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import { useFormat } from "@/lib/format";
import {
  type Archive,
  type ArchiveSpec,
  archiveDownload,
  base,
  type ImportResult,
  importArchive,
  list,
  useArchives,
  useHomeOwner,
} from "./api";
import { m } from "./ids";
import { BackupsScreen, Gate, ScreenHeader, Section, useBackupsChange } from "./parts";

type Secrets = NonNullable<ArchiveSpec["secrets"]>;

const stateStatus: Record<string, Status> = {
  pending: "pending",
  running: "pending",
  done: "ok",
  failed: "error",
};

/** Lines of a text area, trimmed, without the empty ones. */
const lines = (text: string) =>
  text
    .split("\n")
    .map((l) => l.trim())
    .filter(Boolean);

/** Makes an archive of the account, with its secrets kept as the person chooses. */
function MakeArchive({ account, onMade }: { account: string; onMade: () => void }) {
  const intl = useIntl();
  const api = useApi();
  const archives = useArchives();
  const change = useBackupsChange();
  const home = useHomeOwner();
  const [secrets, setSecrets] = useState<Secrets>("encrypted");
  const [recipients, setRecipients] = useState("");
  // An account's people don't have the backup key, so their archives'
  // secrets are encrypted to a key of their own.
  const needsRecipients = secrets === "encrypted" && home.level === "account";
  const submit = (e: FormEvent) => {
    e.preventDefault();
    const kind = archives.kind;
    if (!kind) {
      return;
    }
    const spec: ArchiveSpec = {
      secrets,
      ...(secrets === "encrypted" && lines(recipients).length > 0
        ? { recipients: lines(recipients) }
        : {}),
    };
    change.launch({
      title: intl.formatMessage(m("backups.archives.makeTitle")),
      description: intl.formatMessage(m("backups.archives.makeHelp")),
      send: (options) =>
        createResource(api, kind, { spec, scope: { level: "account", id: account } }, options),
      onApplied: onMade,
    });
  };
  return (
    <Card>
      <CardHeader>
        <CardTitle>{intl.formatMessage(m("backups.archives.make"))}</CardTitle>
        <CardDescription>
          {intl.formatMessage(m("backups.archives.makeDescription"))}
        </CardDescription>
      </CardHeader>
      <CardContent>
        <Form className="flex flex-col gap-4" onSubmit={submit}>
          <RadioGroup
            value={secrets}
            onValueChange={(v) => setSecrets(v as Secrets)}
            aria-label={intl.formatMessage(m("backups.archives.secrets"))}
          >
            {(["encrypted", "omit", "plain"] as const).map((s) => (
              <div key={s} className="flex items-start gap-3">
                <RadioGroupItem id={`archive-secrets-${s}`} value={s} />
                <Label
                  htmlFor={`archive-secrets-${s}`}
                  className="flex flex-col items-start gap-0.5"
                >
                  <span>{intl.formatMessage(m(`backups.archives.secrets.${s}`))}</span>
                  <span className="font-normal text-muted-foreground text-xs">
                    {intl.formatMessage(m(`backups.archives.secrets.${s}.help`))}
                  </span>
                </Label>
              </div>
            ))}
          </RadioGroup>
          {secrets === "encrypted" ? (
            <Field
              label={intl.formatMessage(m("backups.archives.recipients"))}
              description={intl.formatMessage(
                home.level === "account"
                  ? m("backups.archives.recipientsHelp")
                  : m("backups.archives.recipientsAdminHelp"),
              )}
            >
              <Textarea
                rows={3}
                className="font-mono text-xs"
                value={recipients}
                required={needsRecipients}
                placeholder={intl.formatMessage(m("backups.archives.recipientsExample"))}
                onChange={(e) => setRecipients(e.target.value)}
              />
            </Field>
          ) : null}
          {secrets === "plain" ? (
            <Alert tone="warning">{intl.formatMessage(m("backups.archives.plainWarning"))}</Alert>
          ) : null}
          <div>
            <Button
              type="submit"
              disabled={!archives.kind || (needsRecipients && lines(recipients).length === 0)}
            >
              <Package aria-hidden="true" />
              {intl.formatMessage(m("backups.archives.make"))}
            </Button>
          </div>
        </Form>
        {change.dialog}
      </CardContent>
    </Card>
  );
}

/** Imports an archive that is on the server into the account. */
function ImportArchive({ account }: { account: string }) {
  const intl = useIntl();
  const api = useApi();
  const change = useBackupsChange();
  const [path, setPath] = useState("");
  const [identity, setIdentity] = useState("");
  const [renames, setRenames] = useState("");
  const [skipped, setSkipped] = useState<ImportResult["skipped"]>(null);
  const [notes, setNotes] = useState<ImportResult["notes"]>(null);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    const domains: Record<string, string> = {};
    for (const line of lines(renames)) {
      const [from, to] = line.split(/\s*(?:=|→|->)\s*/);
      if (from && to) {
        domains[from] = to;
      }
    }
    change.launch({
      title: intl.formatMessage(m("backups.import.title")),
      description: intl.formatMessage(m("backups.import.help")),
      // The identity opens the archive's secrets and isn't kept, so the
      // import is sent again rather than applied from its preview.
      carriesSecrets: identity.trim() !== "",
      send: async (options) => {
        const result = await importArchive(
          api,
          account,
          {
            path: path.trim(),
            ...(identity.trim() ? { identity: identity.trim() } : {}),
            ...(Object.keys(domains).length > 0 ? { domains } : {}),
          },
          options,
        );
        setSkipped(result.skipped ?? null);
        setNotes(result.notes ?? null);
        return result.changeSet as ChangeSet;
      },
    });
  };
  return (
    <Card>
      <CardHeader>
        <CardTitle>{intl.formatMessage(m("backups.import.title"))}</CardTitle>
        <CardDescription>{intl.formatMessage(m("backups.import.description"))}</CardDescription>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <Form className="flex flex-col gap-4" onSubmit={submit}>
          <Field
            label={intl.formatMessage(m("backups.import.path"))}
            description={intl.formatMessage(m("backups.import.pathHelp"))}
          >
            <Input
              value={path}
              required
              className="font-mono"
              placeholder="/srv/racksail/accounts/acme/acme.tar.zst"
              translate="no"
              onChange={(e) => setPath(e.target.value)}
            />
          </Field>
          <Field
            label={intl.formatMessage(m("backups.import.identity"))}
            description={intl.formatMessage(m("backups.import.identityHelp"))}
          >
            <Input
              type="password"
              autoComplete="off"
              value={identity}
              placeholder="AGE-SECRET-KEY-1..."
              translate="no"
              onChange={(e) => setIdentity(e.target.value)}
            />
          </Field>
          <Field
            label={intl.formatMessage(m("backups.import.domains"))}
            description={intl.formatMessage(m("backups.import.domainsHelp"))}
          >
            <Textarea
              rows={2}
              className="font-mono"
              value={renames}
              placeholder="example.com = example.net"
              translate="no"
              onChange={(e) => setRenames(e.target.value)}
            />
          </Field>
          <div>
            <Button type="submit" variant="outline" disabled={path.trim() === ""}>
              <Upload aria-hidden="true" />
              {intl.formatMessage(m("backups.import.preview"))}
            </Button>
          </div>
        </Form>
        {skipped && skipped.length > 0 ? (
          <Alert
            tone="warning"
            title={intl.formatMessage(m("backups.import.skipped"), { count: skipped.length })}
          >
            <ul className="list-disc ps-5">
              {skipped.map((s) => (
                <li key={s.key}>
                  {s.key}: {s.reason}
                </li>
              ))}
            </ul>
          </Alert>
        ) : null}
        {notes && notes.length > 0 ? (
          <Alert
            tone="warning"
            title={intl.formatMessage(m("backups.import.notes"), { count: notes.length })}
          >
            <ul className="list-disc ps-5">
              {notes.map((n) => (
                <li key={`${n.key} ${n.code}`}>
                  {n.key}: {n.message}
                </li>
              ))}
            </ul>
          </Alert>
        ) : null}
        {change.dialog}
      </CardContent>
    </Card>
  );
}

function ArchiveRow({ archive }: { archive: Archive }) {
  const intl = useIntl();
  const f = useFormat();
  const api = useApi();
  const allowed = usePermission();
  const archives = useArchives();
  const change = useBackupsChange();
  const state = archive.status?.state ?? "pending";
  const words = {
    pending: m("backups.restores.pending"),
    running: m("backups.archives.making"),
    done: m("backups.archives.ready"),
    failed: m("backups.restores.failedState"),
  } as const;
  const kind = archives.kind;
  return (
    <TableRow>
      <TableCell className="tabular-nums">
        <span className="flex flex-col">
          <span>{f.dateTime(new Date(archive.status?.made ?? archive.resource.createdAt))}</span>
          <span className="text-muted-foreground text-xs">
            {intl.formatMessage(
              m(`backups.archives.secrets.${archive.spec.secrets ?? "encrypted"}`),
            )}
          </span>
        </span>
      </TableCell>
      <TableCell>
        <span className="flex flex-col gap-1">
          <StatusDot
            status={stateStatus[state] ?? "unknown"}
            label={intl.formatMessage(words[state])}
          />
          {archive.status?.error ? (
            <span className="text-muted-foreground text-xs">{archive.status.error}</span>
          ) : null}
        </span>
      </TableCell>
      <TableCell className="tabular-nums">
        {archive.status?.sizeBytes
          ? intl.formatMessage(m("backups.archives.size"), {
              size: f.bytes(archive.status.sizeBytes),
              items: archive.status.items ?? 0,
            })
          : f.none}
      </TableCell>
      <TableCell className="tabular-nums">
        {archive.status?.expires ? f.date(new Date(archive.status.expires)) : f.none}
      </TableCell>
      <TableCell>
        <span className="flex flex-wrap justify-end gap-2">
          {state === "done" ? (
            <Button asChild size="sm" variant="outline">
              <a href={archiveDownload(archive.id)} download>
                <Download aria-hidden="true" />
                {intl.formatMessage(m("backups.archives.download"))}
              </a>
            </Button>
          ) : null}
          {kind && allowed("backups.archive.delete") ? (
            <Button
              aria-haspopup="dialog"
              size="sm"
              variant="ghost"
              aria-label={intl.formatMessage(m("backups.archives.delete"))}
              onClick={() =>
                change.launch({
                  title: intl.formatMessage(m("backups.archives.deleteTitle")),
                  send: (options) =>
                    deleteResource(api, kind, archive.id, archive.resource.revision, options),
                })
              }
            >
              <Trash2 aria-hidden="true" />
            </Button>
          ) : null}
          {change.dialog}
        </span>
      </TableCell>
    </TableRow>
  );
}

function Archives() {
  const intl = useIntl();
  const home = useHomeOwner();
  const allowed = usePermission();
  const search = useSearch({ strict: false }) as { account?: unknown };
  const account =
    home.level === "account"
      ? home.id
      : typeof search.account === "string"
        ? search.account
        : undefined;
  const archives = useArchives();
  const items = archives.items
    .filter((a) => !account || a.resource.scope.id === account)
    .sort((a, b) => b.resource.createdAt.localeCompare(a.resource.createdAt));
  return (
    <Gate
      pending={archives.pending}
      error={archives.error}
      failed={intl.formatMessage(m("backups.archives.failed"))}
      onRetry={() => void archives.refetch()}
    >
      <div className="mx-auto flex max-w-5xl flex-col gap-6">
        <ScreenHeader
          title={intl.formatMessage(m("backups.archives.title"))}
          description={intl.formatMessage(m("backups.archives.description"))}
          back={{ to: base, label: intl.formatMessage(m("backups.overview.title")) }}
        />
        {!account ? (
          <Alert tone="info">{intl.formatMessage(m("backups.archives.chooseAccount"))}</Alert>
        ) : null}
        <Section title={intl.formatMessage(m("backups.archives.list"))}>
          {items.length === 0 ? (
            <EmptyState
              icon={Package}
              title={intl.formatMessage(m("backups.archives.empty"))}
              description={intl.formatMessage(m("backups.archives.emptyHelp"))}
            />
          ) : (
            <Table aria-label={intl.formatMessage(m("backups.archives.list"))}>
              <TableHeader>
                <TableRow>
                  <TableHead>{intl.formatMessage(m("backups.archives.made"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("backups.col.state"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("backups.col.size"))}</TableHead>
                  <TableHead>{intl.formatMessage(m("backups.archives.expires"))}</TableHead>
                  <TableHead>
                    <span className="sr-only">
                      {intl.formatMessage(m("backups.restores.actions"))}
                    </span>
                  </TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {items.map((a) => (
                  <ArchiveRow key={a.id} archive={a} />
                ))}
              </TableBody>
            </Table>
          )}
        </Section>
        {account && allowed("backups.archive.create") ? (
          <div className="grid gap-6 lg:grid-cols-2">
            <MakeArchive account={account} onMade={() => void archives.refetch()} />
            <ImportArchive account={account} />
          </div>
        ) : null}
        {list(items).length > 0 ? (
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("backups.archives.keepHelp"))}
          </p>
        ) : null}
      </div>
    </Gate>
  );
}

export default function BackupsArchives() {
  return (
    <BackupsScreen>
      <Archives />
    </BackupsScreen>
  );
}
