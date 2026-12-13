import { useMutation, useQuery } from "@tanstack/react-query";
import { Link, useNavigate, useParams } from "@tanstack/react-router";
import { ArrowLeft, FileUp } from "lucide-react";
import { type ChangeEvent, type FormEvent, useId, useMemo, useRef, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Checkbox, RadioGroup, RadioGroupItem } from "@/design/components/ui/choice";
import { Alert, Badge } from "@/design/components/ui/display";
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
import { ErrorState } from "@/design/components/ui/states";
import {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { type ApiClient, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import { useFormat } from "@/lib/format";
import {
  type ImportPreview,
  type ImportSource,
  importRecords,
  importZone,
  type PreviewBody,
  previewImport,
  type TSIGAlgorithm,
  useConnections,
  type Zone,
} from "../api";
import { wholeNumber } from "../forms";
import { DnsScreen, m } from "../i18n";
import { cleanZoneName, findingsByRow, validZoneName } from "../model";
import { FindingLine, OwnerField, useDnsChange, useOwnerChoice } from "../parts";

const sources: readonly ImportSource[] = ["file", "transfer", "scan", "connection"];

/** The zone records are imported into, when the import was started from one. */
function useTarget(api: ApiClient, id: string | undefined) {
  return useQuery({
    queryKey: ["resources", "dns.zone", "dns", "one", id ?? ""],
    queryFn: () =>
      unwrap(
        api.GET("/api/v1/dns/zones/{id}", { params: { path: { id: id ?? "" } } }),
      ) as Promise<Zone>,
    enabled: id !== undefined,
  });
}

/** The zone an applied import created or filled. */
function zoneOfChange(applied: ChangeSet): string | undefined {
  const changes = applied.changes ?? [];
  return (
    changes.find((c) => c.kind === "dns.zone")?.id ??
    (changes.find((c) => c.kind === "dns.record")?.after as { zone?: string } | undefined)?.zone
  );
}

interface SourceValues {
  name: string;
  source: ImportSource;
  file: string;
  server: string;
  port: string;
  keyName: string;
  keyAlgorithm: TSIGAlgorithm;
  keySecret: string;
  connection: string;
}

/** Where the records come from, asked before they are read. */
function SourceStep({
  target,
  values,
  onChange,
  owner,
  onRead,
  reading,
  error,
}: {
  target: Zone | undefined;
  values: SourceValues;
  onChange: (next: Partial<SourceValues>) => void;
  owner: ReturnType<typeof useOwnerChoice>;
  onRead: () => void;
  reading: boolean;
  error: unknown;
}) {
  const intl = useIntl();
  const connections = useConnections();
  const formId = useId();
  const upload = useRef<HTMLInputElement>(null);
  const [tried, setTried] = useState(false);
  const nameError =
    tried && !target && !validZoneName(values.name)
      ? intl.formatMessage(m("dns.newZone.nameInvalid"))
      : undefined;
  const missing =
    (values.source === "file" && values.file.trim() === "") ||
    (values.source === "transfer" && values.server.trim() === "") ||
    (values.source === "connection" && values.connection === "");
  const portError =
    tried && values.port.trim() !== "" && (wholeNumber(values.port) ?? 70000) > 65535
      ? intl.formatMessage(m("dns.form.notNumber"))
      : undefined;
  const submit = (event: FormEvent) => {
    event.preventDefault();
    setTried(true);
    if ((!target && !validZoneName(values.name)) || missing || portError || !owner.scope) {
      return;
    }
    onRead();
  };
  const readFile = async (event: ChangeEvent<HTMLInputElement>) => {
    const file = event.target.files?.[0];
    if (file) {
      onChange({ file: await file.text() });
    }
  };
  return (
    <Form id={formId} onSubmit={submit} className="flex flex-col gap-4">
      <Card aria-labelledby={`${formId}-zone`}>
        <CardHeader>
          <CardTitle id={`${formId}-zone`}>{intl.formatMessage(m("dns.import.zone"))}</CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          {target ? (
            <p>
              {intl.formatMessage(m("dns.import.into"), {
                zone: (
                  <span key="zone" className="font-medium" translate="no">
                    {target.spec.name}
                  </span>
                ),
              })}
            </p>
          ) : (
            <>
              <Field
                label={intl.formatMessage(m("dns.newZone.name"))}
                description={intl.formatMessage(m("dns.import.nameHelp"))}
                error={nameError}
              >
                <Input
                  value={values.name}
                  onChange={(e) => onChange({ name: e.target.value })}
                  placeholder="example.com"
                  className="max-w-md"
                  spellCheck={false}
                  autoCapitalize="none"
                  translate="no"
                  autoFocus
                />
              </Field>
              <OwnerField owner={owner} label={intl.formatMessage(m("dns.owner.label"))} />
            </>
          )}
        </CardContent>
      </Card>
      <Card aria-labelledby={`${formId}-source`}>
        <CardHeader>
          <CardTitle id={`${formId}-source`}>
            {intl.formatMessage(m("dns.import.source"))}
          </CardTitle>
        </CardHeader>
        <CardContent className="flex flex-col gap-4">
          <RadioGroup
            value={values.source}
            onValueChange={(v) => onChange({ source: v as ImportSource })}
            aria-labelledby={`${formId}-source`}
            className="flex flex-col gap-3"
          >
            {sources.map((s) => (
              <div key={s} className="flex items-start gap-2">
                <RadioGroupItem
                  value={s}
                  id={`${formId}-${s}`}
                  disabled={s === "connection" && (connections.data ?? []).length === 0}
                />
                <div className="flex flex-col gap-0.5">
                  <Label htmlFor={`${formId}-${s}`}>
                    {intl.formatMessage(m("dns.import.sourceName"), { source: s })}
                  </Label>
                  <p className="text-muted-foreground text-xs">
                    {intl.formatMessage(m("dns.import.sourceHelp"), { source: s })}
                  </p>
                </div>
              </div>
            ))}
          </RadioGroup>
          {connections.isError ? (
            <ErrorState
              title={intl.formatMessage(m("dns.import.connectionsFailed"))}
              error={connections.error}
              onRetry={() => void connections.refetch()}
            />
          ) : null}
          {values.source === "file" ? (
            <div className="flex flex-col gap-2">
              <Field
                label={intl.formatMessage(m("dns.import.file"))}
                description={intl.formatMessage(m("dns.import.fileHelp"))}
                error={
                  tried && missing ? intl.formatMessage(m("dns.import.fileMissing")) : undefined
                }
              >
                <Textarea
                  value={values.file}
                  onChange={(e) => onChange({ file: e.target.value })}
                  rows={10}
                  spellCheck={false}
                  translate="no"
                  className="font-mono text-xs"
                  placeholder={
                    "$ORIGIN example.com.\n@ 3600 IN A 203.0.113.10\nwww 3600 IN CNAME example.com."
                  }
                />
              </Field>
              <div>
                {/* The button opens the file input, which stays out of sight and out of the tab order. */}
                <Button variant="outline" size="sm" onClick={() => upload.current?.click()}>
                  <FileUp aria-hidden="true" />
                  {intl.formatMessage(m("dns.import.upload"))}
                </Button>
                <input
                  ref={upload}
                  type="file"
                  accept=".zone,.db,.txt,text/plain"
                  className="hidden"
                  tabIndex={-1}
                  aria-hidden="true"
                  onChange={(e) => void readFile(e)}
                />
              </div>
            </div>
          ) : null}
          {values.source === "transfer" ? (
            <div className="flex flex-col gap-4">
              <div className="flex flex-wrap gap-4">
                <Field
                  label={intl.formatMessage(m("dns.import.server"))}
                  description={intl.formatMessage(m("dns.import.serverHelp"))}
                  error={
                    tried && missing ? intl.formatMessage(m("dns.import.serverMissing")) : undefined
                  }
                  className="min-w-64 flex-1"
                >
                  <Input
                    value={values.server}
                    onChange={(e) => onChange({ server: e.target.value })}
                    placeholder="ns1.old-host.example"
                    spellCheck={false}
                    translate="no"
                  />
                </Field>
                <Field label={intl.formatMessage(m("dns.import.port"))} error={portError}>
                  <Input
                    value={values.port}
                    onChange={(e) => onChange({ port: e.target.value })}
                    placeholder="53"
                    inputMode="numeric"
                    className="w-24"
                  />
                </Field>
              </div>
              <div className="flex flex-col gap-3 rounded-md border border-border p-3">
                <p className="text-sm">{intl.formatMessage(m("dns.import.keyHelp"))}</p>
                <div className="flex flex-wrap gap-4">
                  <Field label={intl.formatMessage(m("dns.transfers.tsigName"))}>
                    <Input
                      value={values.keyName}
                      onChange={(e) => onChange({ keyName: e.target.value })}
                      spellCheck={false}
                      translate="no"
                      className="w-56 font-mono"
                    />
                  </Field>
                  <Field label={intl.formatMessage(m("dns.transfers.algorithm"))}>
                    {(control) => (
                      <Select
                        value={values.keyAlgorithm}
                        onValueChange={(a) => onChange({ keyAlgorithm: a as TSIGAlgorithm })}
                      >
                        <SelectTrigger {...control} className="w-40">
                          <SelectValue />
                        </SelectTrigger>
                        <SelectContent>
                          {(
                            [
                              "hmac-sha256",
                              "hmac-sha384",
                              "hmac-sha512",
                              "hmac-sha1",
                              "hmac-md5",
                            ] as const
                          ).map((a) => (
                            <SelectItem key={a} value={a}>
                              <span translate="no">{a}</span>
                            </SelectItem>
                          ))}
                        </SelectContent>
                      </Select>
                    )}
                  </Field>
                  <Field label={intl.formatMessage(m("dns.transfers.key"))}>
                    <Input
                      type="password"
                      value={values.keySecret}
                      onChange={(e) => onChange({ keySecret: e.target.value })}
                      autoComplete="off"
                      className="w-64 font-mono"
                    />
                  </Field>
                </div>
              </div>
            </div>
          ) : null}
          {values.source === "connection" ? (
            <Field
              label={intl.formatMessage(m("dns.newZone.connection"))}
              error={
                tried && missing
                  ? intl.formatMessage(m("dns.newZone.connectionMissing"))
                  : undefined
              }
            >
              {(control) => (
                <Select
                  value={values.connection}
                  onValueChange={(c) => onChange({ connection: c })}
                >
                  <SelectTrigger {...control} className="max-w-md">
                    <SelectValue placeholder={intl.formatMessage(m("dns.owner.choose"))} />
                  </SelectTrigger>
                  <SelectContent>
                    {(connections.data ?? []).map((c) => (
                      <SelectItem key={c.id} value={c.id}>
                        {c.spec.title}
                      </SelectItem>
                    ))}
                  </SelectContent>
                </Select>
              )}
            </Field>
          ) : null}
          {values.source === "transfer" || values.source === "scan" ? (
            <Alert tone="info">{intl.formatMessage(m("dns.import.outside"))}</Alert>
          ) : null}
        </CardContent>
      </Card>
      {error ? (
        <ErrorState title={intl.formatMessage(m("dns.import.readFailed"))} error={error} />
      ) : null}
      <div className="flex justify-end">
        <Button type="submit" busy={reading}>
          {intl.formatMessage(m("dns.import.read"))}
        </Button>
      </div>
    </Form>
  );
}

/** The records read, to choose from before they are imported. */
function ReviewStep({
  preview,
  target,
  onBack,
  onImport,
}: {
  preview: ImportPreview;
  target: string | undefined;
  onBack: () => void;
  onImport: (indexes: number[], replace: boolean) => void;
}) {
  const intl = useIntl();
  const f = useFormat();
  const records = preview.zone.records ?? [];
  const [chosen, setChosen] = useState<ReadonlySet<number>>(
    () => new Set(records.map((_, i) => i)),
  );
  const [replace, setReplace] = useState(false);
  const found = useMemo(() => findingsByRow(preview.findings ?? []), [preview.findings]);
  const errors = [...chosen].filter((i) =>
    (found.rows.get(String(i)) ?? []).some((x) => x.severity === "error"),
  ).length;
  const all = chosen.size === records.length ? true : chosen.size === 0 ? false : "indeterminate";
  const toggle = (i: number, on: boolean) =>
    setChosen((set) => {
      const next = new Set(set);
      if (on) {
        next.add(i);
      } else {
        next.delete(i);
      }
      return next;
    });
  const joins = target ?? preview.existing;
  const skipped = preview.zone.skipped ?? [];
  return (
    <div className="flex flex-col gap-4">
      <div>
        <Button variant="ghost" size="sm" onClick={onBack}>
          <ArrowLeft aria-hidden="true" className="rtl:rotate-180" />
          {intl.formatMessage(m("dns.import.back"))}
        </Button>
      </div>
      <Alert
        tone="info"
        title={intl.formatMessage(m("dns.import.readTitle"), {
          count: records.length,
          zone: preview.zone.name,
        })}
      >
        {intl.formatMessage(m("dns.import.readHelp"))}
      </Alert>
      {joins && !target ? (
        <Alert
          tone="warning"
          title={intl.formatMessage(m("dns.import.existsTitle"), { zone: preview.zone.name })}
        >
          {intl.formatMessage(m("dns.import.existsHelp"))}
        </Alert>
      ) : null}
      <Card aria-labelledby="dns-import-records">
        <CardHeader>
          <CardTitle id="dns-import-records">
            {intl.formatMessage(m("dns.import.records"))}
          </CardTitle>
          <CardDescription>
            {intl.formatMessage(m("dns.import.chosen"), {
              count: chosen.size,
              total: records.length,
            })}
          </CardDescription>
        </CardHeader>
        <CardContent>
          <Table>
            <TableCaption className="sr-only">
              {intl.formatMessage(m("dns.import.records"))}
            </TableCaption>
            <TableHeader>
              <TableRow className="hover:bg-transparent">
                <TableHead scope="col" className="w-10">
                  <Checkbox
                    checked={all}
                    onCheckedChange={(v) =>
                      setChosen(v === true ? new Set(records.map((_, i) => i)) : new Set())
                    }
                    aria-label={intl.formatMessage(m("dns.import.chooseAll"))}
                  />
                </TableHead>
                <TableHead scope="col">{intl.formatMessage(m("dns.records.name"))}</TableHead>
                <TableHead scope="col">{intl.formatMessage(m("dns.records.type"))}</TableHead>
                <TableHead scope="col">{intl.formatMessage(m("dns.records.ttl"))}</TableHead>
                <TableHead scope="col">{intl.formatMessage(m("dns.records.value"))}</TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {records.map((r, i) => {
                const findings = found.rows.get(String(i)) ?? [];
                return (
                  <TableRow
                    // biome-ignore lint/suspicious/noArrayIndexKey: the linter names records by their place in the list
                    key={i}
                    className="align-top"
                  >
                    <TableCell>
                      <Checkbox
                        checked={chosen.has(i)}
                        onCheckedChange={(v) => toggle(i, v === true)}
                        aria-label={intl.formatMessage(m("dns.import.chooseOne"), {
                          name: r.name,
                          type: r.type,
                        })}
                      />
                    </TableCell>
                    <TableCell className="font-medium" translate="no">
                      {r.name}
                    </TableCell>
                    <TableCell>
                      <Badge variant="outline" translate="no">
                        {r.type}
                      </Badge>
                    </TableCell>
                    <TableCell className="whitespace-nowrap">
                      {r.ttl ? f.duration(r.ttl) : ""}
                    </TableCell>
                    <TableCell>
                      <code className="break-all font-mono text-xs" translate="no">
                        {r.value}
                      </code>
                      {findings.map((x) => (
                        <FindingLine key={`${x.code}:${x.message}`} finding={x} className="mt-1" />
                      ))}
                    </TableCell>
                  </TableRow>
                );
              })}
            </TableBody>
          </Table>
        </CardContent>
      </Card>
      {skipped.length > 0 ? (
        <Card aria-labelledby="dns-import-skipped">
          <CardHeader>
            <CardTitle id="dns-import-skipped">
              {intl.formatMessage(m("dns.import.skipped"), { count: skipped.length })}
            </CardTitle>
            <CardDescription>{intl.formatMessage(m("dns.import.skippedHelp"))}</CardDescription>
          </CardHeader>
          <CardContent>
            <ul className="flex flex-col gap-1 text-sm">
              {skipped.map((s) => (
                <li key={`${s.name}:${s.type}:${s.reason}`}>
                  <span className="font-medium" translate="no">
                    {s.name} {s.type}
                  </span>{" "}
                  <span className="text-muted-foreground">{s.reason}</span>
                </li>
              ))}
            </ul>
          </CardContent>
        </Card>
      ) : null}
      {joins ? (
        <div className="flex items-start gap-2">
          <Checkbox
            id="dns-import-replace"
            checked={replace}
            onCheckedChange={(v) => setReplace(v === true)}
          />
          <div className="flex flex-col gap-0.5">
            <Label htmlFor="dns-import-replace">
              {intl.formatMessage(m("dns.import.replace"))}
            </Label>
            <p className="text-muted-foreground text-xs">
              {intl.formatMessage(m("dns.import.replaceHelp"))}
            </p>
          </div>
        </div>
      ) : null}
      <div className="flex flex-wrap items-center justify-end gap-3">
        {errors > 0 ? (
          <p className="text-danger text-sm">
            {intl.formatMessage(m("dns.import.fixErrors"), { count: errors })}
          </p>
        ) : null}
        <Button
          onClick={() =>
            onImport(
              [...chosen].sort((a, b) => a - b),
              replace,
            )
          }
          disabled={chosen.size === 0 || errors > 0}
        >
          {intl.formatMessage(m("dns.import.preview"), { count: chosen.size })}
        </Button>
      </div>
    </div>
  );
}

function ImportWizard() {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const params = useParams({ strict: false }) as { zoneId?: string };
  const into = params.zoneId || undefined;
  const target = useTarget(api, into);
  const owner = useOwnerChoice();
  const change = useDnsChange();
  const [values, setValues] = useState<SourceValues>({
    name: "",
    source: "file",
    file: "",
    server: "",
    port: "",
    keyName: "",
    keyAlgorithm: "hmac-sha256",
    keySecret: "",
    connection: "",
  });
  const [preview, setPreview] = useState<ImportPreview | null>(null);
  const read = useMutation({
    mutationFn: (body: PreviewBody) => previewImport(api, body),
    onSuccess: setPreview,
  });
  const zone = target.data;

  const startRead = () => {
    const scope = zone?.scope ?? owner.scope;
    if (!scope) {
      return;
    }
    const port = wholeNumber(values.port);
    const body: PreviewBody = {
      source: values.source,
      name: zone?.spec.name ?? cleanZoneName(values.name),
      scope,
      ...(values.source === "file" ? { file: values.file } : {}),
      ...(values.source === "transfer"
        ? {
            server: values.server.trim(),
            ...(port ? { port } : {}),
            ...(values.keyName.trim() && values.keySecret.trim()
              ? {
                  key: {
                    name: values.keyName.trim(),
                    algorithm: values.keyAlgorithm,
                    secret: values.keySecret.trim(),
                  },
                }
              : {}),
          }
        : {}),
      ...(values.source === "connection" ? { connection: values.connection } : {}),
    };
    read.mutate(body);
  };

  const startImport = (p: ImportPreview, indexes: number[], replace: boolean) => {
    const all = p.zone.records ?? [];
    const records = indexes.flatMap((i) => (all[i] ? [all[i]] : []));
    const joins = zone?.id ?? p.existing;
    const source = values.source;
    const scope = zone?.scope ?? owner.scope;
    if (!scope) {
      return;
    }
    change.start({
      title: intl.formatMessage(m("dns.import.title"), { zone: p.zone.name }),
      send: (options) =>
        joins
          ? importRecords(api, joins, { records, source, ...(replace ? { replace } : {}) }, options)
          : importZone(
              api,
              {
                name: p.zone.name,
                scope,
                records,
                source,
                ...(p.zone.ttl ? { ttl: p.zone.ttl } : {}),
              },
              options,
            ),
      onApplied: (applied) => {
        const id = joins ?? zoneOfChange(applied);
        void navigate({ to: id ? `/dns/zones/${id}` : "/dns/zones" });
      },
    });
  };

  if (into && target.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("dns.zone.failed"))}
        error={target.error}
        onRetry={() => void target.refetch()}
        headingLevel={1}
      />
    );
  }
  return (
    <div className="mx-auto flex max-w-4xl flex-col gap-6">
      <header className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{intl.formatMessage(m("dns.import.heading"))}</h1>
        <p className="text-muted-foreground">{intl.formatMessage(m("dns.import.description"))}</p>
      </header>
      {preview ? (
        <ReviewStep
          preview={preview}
          target={zone?.id}
          onBack={() => setPreview(null)}
          onImport={(indexes, replace) => startImport(preview, indexes, replace)}
        />
      ) : into && target.isPending ? null : (
        <SourceStep
          target={zone}
          values={values}
          onChange={(next) => setValues((v) => ({ ...v, ...next }))}
          owner={owner}
          onRead={startRead}
          reading={read.isPending}
          error={read.error ?? undefined}
        />
      )}
      {zone ? (
        <p className="text-sm">
          <Link
            activeOptions={{ exact: true }}
            to={`/dns/zones/${zone.id}`}
            className="rounded-sm text-primary underline-offset-4 hover:underline focus-visible:focus-ring"
          >
            {intl.formatMessage(m("dns.import.backToZone"), { zone: zone.spec.name })}
          </Link>
        </p>
      ) : null}
      {change.dialog}
    </div>
  );
}

/** Imports a zone, or records into one, from a zone file, a transfer, a scan or another DNS service. */
export default function ImportScreen() {
  return (
    <DnsScreen>
      <ImportWizard />
    </DnsScreen>
  );
}
