import { Disc3, Download, Trash2, Upload as UploadIcon, X } from "lucide-react";
import { type FormEvent, useEffect, useId, useMemo, useRef, useState } from "react";
import { type IntlShape, useIntl } from "react-intl";
import { useShowOnScreen } from "@/app/contributions";
import { usePermission } from "@/app/modules";
import { createResource } from "@/app/screens/resources/api";
import { type Kind, phaseOf } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import { PhaseBadge } from "@/app/screens/resources/values";
import { DataTable } from "@/design/components/data-table/data-table";
import type { Column } from "@/design/components/data-table/model";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Alert, Badge, Progress } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/design/components/ui/tabs";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { type Formatters, useFormat } from "@/lib/format";
import {
  asISO,
  type ISO,
  type ISOSpec,
  type Owner,
  ownerParam,
  useCatalog,
  useHomeOwner,
} from "../api";
import { useChange } from "../change";
import { m } from "../m";
import { useKindActions, VmsScreen } from "../shared";
import {
  cancelUpload,
  getUpload,
  rememberedUpload,
  rememberUpload,
  sendFile,
  startUpload,
} from "../upload";

const windowsVersions = ["w11", "w10", "2k25", "2k22", "2k19", "2k16"] as const;
const sha256 = /^[0-9a-f]{64}$/;
const checksum = /^([0-9a-f]{64}|[0-9a-f]{128})$/;
const httpsURL = /^https:\/\/\S+$/;
const isoName = /^[A-Za-z0-9][A-Za-z0-9._+ ()-]{0,120}\.(iso|ISO)$/;

/** The file name at the end of a URL, as an image's name in the library. */
export function nameFromURL(url: string): string {
  try {
    const last = decodeURIComponent(new URL(url).pathname.split("/").pop() ?? "");
    return isoName.test(last) ? last : "";
  } catch {
    return "";
  }
}

/** What installs from an image, and for Windows media which drivers go into it. */
function WhatItIs({
  os,
  onOS,
  drivers,
  onDrivers,
  version,
  onVersion,
  images,
}: {
  os: string;
  onOS: (os: string) => void;
  drivers: string;
  onDrivers: (id: string) => void;
  version: string;
  onVersion: (v: string) => void;
  images: ISO[];
}) {
  const intl = useIntl();
  const driverImages = images.filter((i) => i.spec.os === "other" && i.status?.phase === "ready");
  return (
    <>
      <Field label={intl.formatMessage(m("vms.isos.os"))}>
        <Select value={os} onValueChange={onOS}>
          <SelectTrigger>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {(["linux", "windows", "other"] as const).map((o) => (
              <SelectItem key={o} value={o}>
                {intl.formatMessage(m(`vms.os.${o}`))}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      </Field>
      {os === "windows" ? (
        <>
          <Field
            label={intl.formatMessage(m("vms.isos.drivers"))}
            description={intl.formatMessage(m("vms.isos.driversHelp"))}
          >
            <Select
              value={drivers || "none"}
              onValueChange={(v) => onDrivers(v === "none" ? "" : v)}
            >
              <SelectTrigger>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="none">{intl.formatMessage(m("vms.isos.noDrivers"))}</SelectItem>
                {driverImages.map((i) => (
                  <SelectItem key={i.id} value={i.id}>
                    {i.spec.name}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </Field>
          {drivers ? (
            <Field label={intl.formatMessage(m("vms.isos.windowsVersion"))}>
              <Select value={version} onValueChange={onVersion}>
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  {windowsVersions.map((v) => (
                    <SelectItem key={v} value={v}>
                      {intl.formatMessage(m(`vms.windows.${v}`))}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </Field>
          ) : null}
        </>
      ) : null}
    </>
  );
}

function windowsPart(os: string, drivers: string, version: string): Partial<ISOSpec> {
  return os === "windows" && drivers
    ? { drivers, windowsVersion: version as ISOSpec["windowsVersion"] }
    : {};
}

/** A download the library is asked for: what to fetch and what to check it against. */
export function downloadSpec(f: {
  url: string;
  name: string;
  how: "value" | "list";
  value: string;
  list: string;
  os: string;
  drivers: string;
  version: string;
}): ISOSpec {
  const v = f.value.trim().toLowerCase();
  return {
    name: f.name.trim(),
    os: f.os as ISOSpec["os"],
    source: {
      type: "url",
      url: f.url.trim(),
      checksum:
        f.how === "value"
          ? { algorithm: v.length === 128 ? "sha512" : "sha256", value: v }
          : { algorithm: "sha256", list: f.list.trim() },
    },
    ...windowsPart(f.os, f.drivers, f.version),
  };
}

/** Adds an image downloaded over https, checked against its checksum. */
function DownloadForm({
  images,
  onSubmit,
  preset,
}: {
  images: ISO[];
  onSubmit: (spec: ISOSpec) => void;
  preset?: { url: string; name: string; os: string } | undefined;
}) {
  const intl = useIntl();
  const [url, setURL] = useState(preset?.url ?? "");
  const [name, setName] = useState(preset?.name ?? "");
  const [how, setHow] = useState<"value" | "list">("value");
  const [value, setValue] = useState("");
  const [sums, setSums] = useState("");
  const [os, setOS] = useState(preset?.os ?? "linux");
  const [drivers, setDrivers] = useState("");
  const [version, setVersion] = useState("w11");
  const [tried, setTried] = useState(false);
  useEffect(() => {
    if (preset) {
      setURL(preset.url);
      setName(preset.name);
      setOS(preset.os);
    }
  }, [preset]);
  const urlBad = !httpsURL.test(url.trim());
  const nameBad = !isoName.test(name.trim());
  const sumBad =
    how === "value" ? !checksum.test(value.trim().toLowerCase()) : !httpsURL.test(sums.trim());
  const submit = (event: FormEvent) => {
    event.preventDefault();
    setTried(true);
    if (urlBad || nameBad || sumBad) {
      return;
    }
    onSubmit(downloadSpec({ url, name, how, value, list: sums, os, drivers, version }));
  };
  return (
    <Form className="grid gap-4 md:grid-cols-2" onSubmit={submit}>
      <Field
        label={intl.formatMessage(m("vms.isos.url"))}
        className="md:col-span-2"
        error={tried && urlBad ? intl.formatMessage(m("vms.isos.urlBad")) : undefined}
      >
        <Input
          value={url}
          inputMode="url"
          spellCheck={false}
          onChange={(e) => {
            const next = e.target.value;
            if (!name || name === nameFromURL(url)) {
              setName(nameFromURL(next));
            }
            setURL(next);
          }}
        />
      </Field>
      <Field
        label={intl.formatMessage(m("vms.isos.name"))}
        error={tried && nameBad ? intl.formatMessage(m("vms.isos.nameBad")) : undefined}
      >
        <Input value={name} onChange={(e) => setName(e.target.value)} />
      </Field>
      <Field label={intl.formatMessage(m("vms.isos.checkHow"))}>
        <Select value={how} onValueChange={(v) => setHow(v as "value" | "list")}>
          <SelectTrigger>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="value">{intl.formatMessage(m("vms.isos.checkValue"))}</SelectItem>
            <SelectItem value="list">{intl.formatMessage(m("vms.isos.checkList"))}</SelectItem>
          </SelectContent>
        </Select>
      </Field>
      {how === "value" ? (
        <Field
          label={intl.formatMessage(m("vms.isos.checksum"))}
          description={intl.formatMessage(m("vms.isos.checksumHelp"))}
          className="md:col-span-2"
          error={tried && sumBad ? intl.formatMessage(m("vms.isos.checksumBad")) : undefined}
        >
          <Input
            value={value}
            spellCheck={false}
            onChange={(e) => setValue(e.target.value)}
            className="font-mono"
          />
        </Field>
      ) : (
        <Field
          label={intl.formatMessage(m("vms.isos.list"))}
          description={intl.formatMessage(m("vms.isos.listHelp"))}
          className="md:col-span-2"
          error={tried && sumBad ? intl.formatMessage(m("vms.isos.urlBad")) : undefined}
        >
          <Input
            value={sums}
            inputMode="url"
            spellCheck={false}
            onChange={(e) => setSums(e.target.value)}
          />
        </Field>
      )}
      <WhatItIs
        os={os}
        onOS={setOS}
        drivers={drivers}
        onDrivers={setDrivers}
        version={version}
        onVersion={setVersion}
        images={images}
      />
      <div className="md:col-span-2">
        <Button type="submit">
          <Download aria-hidden="true" />
          {intl.formatMessage(m("vms.isos.download"))}
        </Button>
      </div>
    </Form>
  );
}

type Sending = { name: string; sent: number; total: number; id?: string; error?: unknown };

/**
 * Sends an image from the browser in pieces, carrying on with an upload
 * the same file started before, and adds it to the library once every
 * piece is there.
 */
function UploadForm({
  owner,
  images,
  onSubmit,
}: {
  owner: Owner;
  images: ISO[];
  onSubmit: (spec: ISOSpec) => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const f = useFormat();
  const fileId = useId();
  const [file, setFile] = useState<File | null>(null);
  const [sum, setSum] = useState("");
  const [os, setOS] = useState("linux");
  const [drivers, setDrivers] = useState("");
  const [version, setVersion] = useState("w11");
  const [sending, setSending] = useState<Sending | null>(null);
  const abort = useRef<AbortController | null>(null);
  useEffect(() => () => abort.current?.abort(), []);
  const param = ownerParam(owner);
  const sumBad = sum.trim() !== "" && !sha256.test(sum.trim().toLowerCase());
  const nameBad = file !== null && !isoName.test(file.name);
  const working = sending !== null && !sending.error;

  const send = async () => {
    if (!file || sumBad || nameBad) {
      return;
    }
    const controller = new AbortController();
    abort.current = controller;
    setSending({ name: file.name, sent: 0, total: file.size });
    try {
      let upload = null;
      const before = rememberedUpload(file);
      if (before) {
        upload = await getUpload(api, param, before).catch(() => null);
      }
      if (!upload) {
        upload = await startUpload(api, param, file, sum.trim().toLowerCase() || undefined);
        rememberUpload(file, upload.id);
      }
      const id = upload.id;
      setSending((s) => (s ? { ...s, id } : s));
      const done = await sendFile(api, param, upload, file, {
        signal: controller.signal,
        onProgress: (sent, total) => setSending((s) => (s ? { ...s, sent, total } : s)),
      });
      rememberUpload(file, undefined);
      onSubmit({
        name: file.name,
        os: os as ISOSpec["os"],
        source: {
          type: "upload",
          upload: done.id,
          sizeBytes: done.sizeBytes,
          ...(done.sha256 ? { sha256: done.sha256 } : {}),
        },
        ...windowsPart(os, drivers, version),
      });
      setSending(null);
      setFile(null);
    } catch (error) {
      setSending((s) => (s ? { ...s, error } : s));
    }
  };

  const giveUp = async () => {
    abort.current?.abort();
    const id = sending?.id;
    if (id) {
      await cancelUpload(api, param, id).catch(() => {});
    }
    if (file) {
      rememberUpload(file, undefined);
    }
    setSending(null);
  };

  return (
    <div className="grid gap-4 md:grid-cols-2">
      <Field
        id={fileId}
        label={intl.formatMessage(m("vms.isos.file"))}
        className="md:col-span-2"
        error={nameBad ? intl.formatMessage(m("vms.isos.nameBad")) : undefined}
      >
        <Input
          type="file"
          accept=".iso,application/x-iso9660-image"
          disabled={working}
          onChange={(e) => setFile(e.target.files?.[0] ?? null)}
        />
      </Field>
      <Field
        label={intl.formatMessage(m("vms.isos.sha256"))}
        description={intl.formatMessage(m("vms.isos.sha256Help"))}
        className="md:col-span-2"
        error={sumBad ? intl.formatMessage(m("vms.isos.checksumBad")) : undefined}
      >
        <Input
          value={sum}
          spellCheck={false}
          onChange={(e) => setSum(e.target.value)}
          className="font-mono"
        />
      </Field>
      <WhatItIs
        os={os}
        onOS={setOS}
        drivers={drivers}
        onDrivers={setDrivers}
        version={version}
        onVersion={setVersion}
        images={images}
      />
      {sending ? (
        <div className="flex flex-col gap-2 md:col-span-2">
          <Progress
            value={sending.total > 0 ? (sending.sent / sending.total) * 100 : 0}
            aria-label={intl.formatMessage(m("vms.isos.sending"), { name: sending.name })}
          />
          <p className="text-muted-foreground text-sm" aria-live="polite">
            {intl.formatMessage(m("vms.isos.sent"), {
              sent: f.bytes(sending.sent, { binary: true }),
              total: f.bytes(sending.total, { binary: true }),
            })}
          </p>
          {sending.error ? (
            <Alert tone="danger" title={intl.formatMessage(m("vms.isos.uploadFailed"))}>
              {errorMessage(intl, sending.error)}
            </Alert>
          ) : null}
        </div>
      ) : null}
      <div className="flex flex-wrap gap-2 md:col-span-2">
        <Button
          onClick={() => void send()}
          disabled={!file || sumBad || nameBad || working}
          busy={working}
        >
          <UploadIcon aria-hidden="true" />
          {intl.formatMessage(sending?.error ? m("vms.isos.resume") : m("vms.isos.upload"))}
        </Button>
        {sending ? (
          <Button variant="outline" onClick={() => void giveUp()}>
            <X aria-hidden="true" />
            {intl.formatMessage(m("vms.isos.cancel"))}
          </Button>
        ) : null}
      </div>
    </div>
  );
}

function isoColumns(
  intl: IntlShape,
  f: Formatters,
  canDelete: boolean,
  onDelete: (iso: ISO) => void,
): Column<ISO>[] {
  return [
    {
      id: "name",
      header: intl.formatMessage(m("vms.isos.name")),
      value: (i) => i.spec.name,
      sortable: true,
      filter: "text",
      width: "minmax(16rem, 3fr)",
      cell: (i) => (
        <div className="flex min-w-0 flex-col gap-0.5">
          <span className="truncate font-medium">{i.spec.name}</span>
          {i.status?.sha256 ? (
            <code
              className="truncate font-mono text-muted-foreground text-xs"
              title={i.status.sha256}
            >
              {i.status.sha256.slice(0, 16)}
            </code>
          ) : null}
        </div>
      ),
    },
    {
      id: "os",
      header: intl.formatMessage(m("vms.isos.os")),
      value: (i) => i.spec.os || "other",
      sortable: true,
      filter: {
        options: (["linux", "windows", "other"] as const).map((o) => ({
          value: o,
          label: intl.formatMessage(m(`vms.os.${o}`)),
        })),
      },
      width: "minmax(10rem, 1fr)",
      cell: (i) => (
        <div className="flex flex-wrap gap-1">
          <Badge variant="outline">
            {intl.formatMessage(
              m(`vms.os.${(i.spec.os || "other") as "linux" | "windows" | "other"}`),
            )}
          </Badge>
          {i.status?.prepared ? (
            <Badge variant="info">{intl.formatMessage(m("vms.isos.withDrivers"))}</Badge>
          ) : null}
        </div>
      ),
    },
    {
      id: "size",
      header: intl.formatMessage(m("vms.isos.size")),
      value: (i) => i.status?.sizeBytes ?? 0,
      sortable: true,
      align: "end",
      width: "8rem",
      cell: (i) => (
        <span className="tabular-nums">
          {i.status?.sizeBytes ? f.bytes(i.status.sizeBytes, { binary: true }) : null}
        </span>
      ),
    },
    {
      id: "state",
      header: intl.formatMessage(m("vms.isos.state")),
      value: (i) => phaseOf(i),
      sortable: true,
      width: "minmax(9rem, 1fr)",
      cell: (i) => <PhaseBadge phase={phaseOf(i)} />,
    },
    {
      id: "actions",
      header: intl.formatMessage(m("vms.machines.actions")),
      width: "4rem",
      align: "end",
      hideable: false,
      cell: (i) =>
        canDelete && !i.deletedAt ? (
          <Button
            variant="ghost"
            size="icon-sm"
            aria-label={intl.formatMessage(m("vms.isos.delete"), { name: i.spec.name })}
            onClick={() => onDelete(i)}
          >
            <Trash2 aria-hidden="true" />
          </Button>
        ) : null,
    },
  ];
}

function Library({ kind, adding }: { kind: Kind; adding: boolean }) {
  const intl = useIntl();
  const api = useApi();
  const f = useFormat();
  const allowed = usePermission();
  const owner = useHomeOwner();
  const list = useResourceList(kind);
  const catalog = useCatalog();
  const change = useChange();
  const { run, dialog } = useKindActions();
  const [tab, setTab] = useState<"download" | "upload">("download");
  const [preset, setPreset] = useState<{ url: string; name: string; os: string } | undefined>(
    undefined,
  );
  const addRef = useRef<HTMLDivElement>(null);
  useShowOnScreen({ kind: kind.name });
  const may = (operation: string) => allowed(`${kind.name}.${operation}`);
  const images = useMemo(() => (list.data?.items ?? []).map(asISO), [list.data]);
  const canDelete = allowed(`${kind.name}.delete`);
  const columns = useMemo(
    () => isoColumns(intl, f, canDelete, (i) => run(kind, [i])),
    [intl, f, kind, canDelete, run],
  );
  useEffect(() => {
    if (adding) {
      addRef.current?.scrollIntoView({ block: "start" });
      addRef.current?.querySelector<HTMLElement>("input")?.focus();
    }
  }, [adding]);
  const add = (spec: ISOSpec) =>
    change.start(
      { title: intl.formatMessage(m("vms.isos.addTitle"), { name: spec.name }) },
      (options) =>
        createResource(
          api,
          kind,
          { spec, scope: owner.level === "account" && owner.id ? owner : { level: "server" } },
          options,
        ),
    );
  const drivers = catalog.data?.drivers;
  const hasDrivers = images.some((i) => i.spec.source.url === drivers?.url);
  const canAdd = may("create");
  return (
    <div className="mx-auto flex max-w-6xl flex-col gap-6">
      <header className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{intl.formatMessage(m("vms.isos.title"))}</h1>
        <p className="max-w-prose text-muted-foreground">
          {intl.formatMessage(m("vms.isos.description"))}
        </p>
      </header>
      {drivers && !hasDrivers && canAdd ? (
        <Alert
          tone="info"
          title={intl.formatMessage(m("vms.isos.driversTitle"))}
          actions={
            <Button
              variant="outline"
              size="sm"
              onClick={() => {
                setTab("download");
                setPreset({ url: drivers.url, name: drivers.name, os: "other" });
                addRef.current?.scrollIntoView({ block: "start" });
              }}
            >
              {intl.formatMessage(m("vms.isos.addDrivers"))}
            </Button>
          }
        >
          {intl.formatMessage(m("vms.isos.driversHint"))}
        </Alert>
      ) : null}
      {list.isError ? (
        <ErrorState
          title={intl.formatMessage(m("vms.isos.failed"))}
          error={list.error}
          onRetry={() => void list.refetch()}
        />
      ) : (
        <DataTable
          id="vms.isos"
          label={intl.formatMessage(m("vms.isos.title"))}
          rows={images}
          rowKey={(i) => i.id}
          columns={columns}
          loading={list.isPending}
          empty={
            <EmptyState
              icon={Disc3}
              title={intl.formatMessage(m("vms.isos.empty"))}
              description={intl.formatMessage(m("vms.isos.emptyHelp"))}
            />
          }
        />
      )}
      {canAdd ? (
        <div ref={addRef} className="scroll-mt-4">
          <Card>
            <CardHeader>
              <CardTitle>{intl.formatMessage(m("vms.isos.addHeading"))}</CardTitle>
              <CardDescription>{intl.formatMessage(m("vms.isos.addHelp"))}</CardDescription>
            </CardHeader>
            <CardContent>
              <Tabs
                value={tab}
                onValueChange={(v) => setTab(v as "download" | "upload")}
                className="flex flex-col"
              >
                <TabsList aria-label={intl.formatMessage(m("vms.isos.addHeading"))}>
                  <TabsTrigger value="download">
                    <Download aria-hidden="true" />
                    {intl.formatMessage(m("vms.isos.downloadTitle"))}
                  </TabsTrigger>
                  <TabsTrigger value="upload">
                    <UploadIcon aria-hidden="true" />
                    {intl.formatMessage(m("vms.isos.uploadTitle"))}
                  </TabsTrigger>
                </TabsList>
                <TabsContent value="download" className="flex flex-col gap-4">
                  <p className="text-muted-foreground text-sm">
                    {intl.formatMessage(m("vms.isos.downloadHelp"))}
                  </p>
                  <DownloadForm images={images} onSubmit={add} preset={preset} />
                </TabsContent>
                <TabsContent value="upload" className="flex flex-col gap-4">
                  <p className="text-muted-foreground text-sm">
                    {intl.formatMessage(m("vms.isos.uploadHelp"))}
                  </p>
                  <UploadForm owner={owner} images={images} onSubmit={add} />
                </TabsContent>
              </Tabs>
            </CardContent>
          </Card>
        </div>
      ) : null}
      {dialog}
      {change.dialog}
    </div>
  );
}

/** The ISO library, and with adding set its forms to add an image, as /vms/isos/new opens it. */
export function ISOLibrary({ adding = false }: { adding?: boolean }) {
  return <VmsScreen>{(kinds) => <Library kind={kinds.iso} adding={adding} />}</VmsScreen>;
}

/** /vms/isos: the ISO library, downloads checked against their checksums and uploads in pieces. */
export default function ISOScreen() {
  return <ISOLibrary />;
}
