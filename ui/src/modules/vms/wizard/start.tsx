import { Box, Copy, FileUp, Import, LayoutTemplate, Monitor, Plus, Trash2 } from "lucide-react";
import { type ChangeEvent, useId, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import type { Kind } from "@/app/screens/resources/kinds";
import { Button } from "@/design/components/ui/button";
import {
  Card,
  CardContent,
  CardDescription,
  CardHeader,
  CardTitle,
} from "@/design/components/ui/card";
import { Alert, Badge } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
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
import { Tabs, TabsContent, TabsList, TabsTrigger } from "@/design/components/ui/tabs";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { useFormat } from "@/lib/format";
import { cn } from "@/lib/utils";
import {
  type BuiltinTemplate,
  type Imported,
  inspectImport,
  list,
  type Machine,
  type MachineSpec,
  type Owner,
  type Template,
  type TemplateSpec,
  useCatalog,
} from "../api";
import { m } from "../m";
import type { Draft } from "../screens/new";
import { cloneSpec, freeName, specFromTemplate } from "../wizard";
import { ImportUploadField } from "./upload-field";

/** What a new machine was started from, as the later steps say it. */
export type Origin =
  | { kind: "template"; title: string; needs: string[] }
  | { kind: "clone"; title: string }
  | { kind: "import"; imported: Imported }
  | { kind: "backup" };

type Way = "template" | "clone" | "import" | "backup";

/** A template the wizard offers: one Racksail comes with, or one people saved. */
interface Offered {
  key: string;
  template: TemplateSpec;
  needs: string[];
  saved: boolean;
}

/** The templates to offer: the popular built-in ones first, then the saved ones, then the rest. */
export function offeredTemplates(
  builtin: readonly BuiltinTemplate[],
  saved: readonly Template[],
): Offered[] {
  const of = (b: BuiltinTemplate): Offered => ({
    key: `builtin:${b.id}`,
    template: b.template,
    needs: list(b.needs),
    saved: false,
  });
  return [
    ...builtin.filter((b) => b.popular).map(of),
    ...saved
      .filter((t) => !t.deletedAt)
      .map((t) => ({ key: t.id, template: t.spec, needs: [], saved: true })),
    ...builtin.filter((b) => !b.popular).map(of),
  ];
}

function TemplateCard({
  offered,
  chosen,
  onChoose,
}: {
  offered: Offered;
  chosen: boolean;
  onChoose: () => void;
}) {
  const intl = useIntl();
  const f = useFormat();
  const t = offered.template;
  const Icon = t.type === "container" ? Box : Monitor;
  return (
    <button
      type="button"
      aria-pressed={chosen}
      onClick={onChoose}
      className={cn(
        "flex h-full flex-col gap-2 rounded-lg border bg-card p-4 text-start transition-colors hover:bg-accent focus-visible:focus-ring",
        chosen ? "border-primary ring-1 ring-primary" : "border-border",
      )}
    >
      <span className="flex items-center gap-2 font-medium">
        <Icon className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
        {t.name}
      </span>
      {t.description ? (
        <span className="text-muted-foreground text-sm">{t.description}</span>
      ) : null}
      <span className="mt-auto flex flex-wrap gap-1">
        <Badge variant="outline">
          {intl.formatMessage(t.type === "container" ? m("vms.type.container") : m("vms.type.vm"))}
        </Badge>
        <Badge variant="neutral">
          {intl.formatMessage(m("vms.wizard.templateSize"), {
            cpus: t.cpus,
            memory: f.bytes(t.memoryMB * 1048576, { binary: true }),
            disk: f.bytes(t.diskGB * 1073741824, { binary: true }),
          })}
        </Badge>
        {offered.saved ? (
          <Badge variant="accent">{intl.formatMessage(m("vms.wizard.saved"))}</Badge>
        ) : null}
      </span>
    </button>
  );
}

function TemplatesTab({
  saved,
  chosen,
  onChoose,
}: {
  saved: readonly Template[];
  chosen: string;
  onChoose: (key: string) => void;
}) {
  const intl = useIntl();
  const catalog = useCatalog();
  if (catalog.isPending) {
    return <Skeleton className="h-64 w-full" />;
  }
  if (catalog.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("vms.wizard.catalogFailed"))}
        error={catalog.error}
        onRetry={() => void catalog.refetch()}
      />
    );
  }
  const offered = offeredTemplates(list(catalog.data?.templates), saved);
  return (
    <ul
      className="grid gap-3 sm:grid-cols-2 lg:grid-cols-3"
      aria-label={intl.formatMessage(m("vms.wizard.templates"))}
    >
      {offered.map((o) => (
        <li key={o.key}>
          <TemplateCard offered={o} chosen={chosen === o.key} onChoose={() => onChoose(o.key)} />
        </li>
      ))}
    </ul>
  );
}

/** A path of the source server and where it is on this one, as an import maps it. */
interface PathRow {
  from: string;
  to: string;
}

function ImportTab({
  owner,
  onRead,
  imported,
}: {
  owner: Owner;
  onRead: (imported: Imported | null) => void;
  imported: Imported | null;
}) {
  const intl = useIntl();
  const api = useApi();
  const f = useFormat();
  const fileId = useId();
  const [definition, setDefinition] = useState("");
  const [rows, setRows] = useState<PathRow[]>([{ from: "/mnt/user", to: "" }]);
  const [reading, setReading] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const read = async () => {
    setReading(true);
    setError(null);
    try {
      const paths = Object.fromEntries(
        rows.filter((r) => r.from.trim() && r.to.trim()).map((r) => [r.from.trim(), r.to.trim()]),
      );
      onRead(await inspectImport(api, owner, definition, paths));
    } catch (e) {
      setError(e);
      onRead(null);
    } finally {
      setReading(false);
    }
  };
  const fromFile = async (event: ChangeEvent<HTMLInputElement>) => {
    const file = event.target.files?.[0];
    if (file) {
      setDefinition(await file.text());
      onRead(null);
    }
  };
  return (
    <div className="flex flex-col gap-4">
      <p className="text-muted-foreground text-sm">{intl.formatMessage(m("vms.import.help"))}</p>
      <Field
        label={intl.formatMessage(m("vms.import.definition"))}
        description={intl.formatMessage(m("vms.import.definitionHelp"))}
      >
        <Textarea
          value={definition}
          onChange={(e) => {
            setDefinition(e.target.value);
            onRead(null);
          }}
          rows={8}
          spellCheck={false}
          className="font-mono text-xs"
        />
      </Field>
      <Field id={fileId} label={intl.formatMessage(m("vms.import.file"))}>
        <Input
          type="file"
          accept=".xml,text/xml,application/xml"
          onChange={(e) => void fromFile(e)}
        />
      </Field>
      <fieldset className="flex flex-col gap-2">
        <legend className="mb-1 font-medium text-sm">
          {intl.formatMessage(m("vms.import.paths"))}
        </legend>
        <p className="text-muted-foreground text-xs">
          {intl.formatMessage(m("vms.import.pathsHelp"))}
        </p>
        {rows.map((row, i) => (
          <div key={`path-${i.toString()}`} className="flex flex-wrap items-end gap-2">
            <Field label={intl.formatMessage(m("vms.import.from"))} className="min-w-48 flex-1">
              <Input
                value={row.from}
                spellCheck={false}
                className="font-mono"
                onChange={(e) =>
                  setRows(rows.map((r, j) => (j === i ? { ...r, from: e.target.value } : r)))
                }
              />
            </Field>
            <Field label={intl.formatMessage(m("vms.import.to"))} className="min-w-48 flex-1">
              <Input
                value={row.to}
                spellCheck={false}
                placeholder={intl.formatMessage(m("vms.import.toExample"))}
                className="font-mono"
                onChange={(e) =>
                  setRows(rows.map((r, j) => (j === i ? { ...r, to: e.target.value } : r)))
                }
              />
            </Field>
            <Button
              variant="ghost"
              size="icon"
              aria-label={intl.formatMessage(m("vms.import.removePath"))}
              onClick={() => setRows(rows.filter((_, j) => j !== i))}
            >
              <Trash2 aria-hidden="true" />
            </Button>
          </div>
        ))}
        <Button
          variant="outline"
          size="sm"
          className="self-start"
          onClick={() => setRows([...rows, { from: "", to: "" }])}
        >
          <Plus aria-hidden="true" />
          {intl.formatMessage(m("vms.import.addPath"))}
        </Button>
      </fieldset>
      <Button
        variant="secondary"
        className="self-start"
        disabled={definition.trim() === ""}
        busy={reading}
        onClick={() => void read()}
      >
        <FileUp aria-hidden="true" />
        {intl.formatMessage(m("vms.import.read"))}
      </Button>
      {error ? (
        <Alert tone="danger" title={intl.formatMessage(m("vms.import.failed"))}>
          {errorMessage(intl, error)}
        </Alert>
      ) : null}
      {imported ? (
        <Card>
          <CardHeader>
            <CardTitle>
              {intl.formatMessage(m("vms.import.found"), { name: imported.spec.name })}
            </CardTitle>
            <CardDescription>
              {intl.formatMessage(m("vms.import.foundHelp"), {
                cpus: imported.spec.cpus,
                memory: f.bytes(imported.spec.memoryMB * 1048576, { binary: true }),
              })}
            </CardDescription>
          </CardHeader>
          <CardContent className="flex flex-col gap-3">
            <ul className="flex flex-col divide-y divide-border">
              {list(imported.disks).map((d, i) => (
                <li key={`${d.path}-${i.toString()}`} className="flex flex-col gap-1 py-2">
                  <span className="flex flex-wrap items-center gap-2">
                    <code className="font-mono text-xs">{d.found || d.path}</code>
                    <Badge variant="outline">{d.format}</Badge>
                    {d.sizeBytes ? (
                      <span className="text-muted-foreground text-xs">
                        {f.bytes(d.sizeBytes, { binary: true })}
                      </span>
                    ) : null}
                  </span>
                  {d.problem ? <span className="text-danger text-xs">{d.problem}</span> : null}
                </li>
              ))}
            </ul>
            {list(imported.notes).length > 0 ? (
              <Alert tone="info" title={intl.formatMessage(m("vms.import.notes"))}>
                <ul className="flex list-disc flex-col gap-1 ps-4">
                  {list(imported.notes).map((n) => (
                    <li key={`${n.code}-${n.message}`}>{n.message}</li>
                  ))}
                </ul>
              </Alert>
            ) : null}
          </CardContent>
        </Card>
      ) : null}
    </div>
  );
}

/** Whether every disk image an import names can be imported as it is. */
export function importReady(imported: Imported | null): imported is Imported {
  return imported !== null && list(imported.disks).every((d) => !d.problem);
}

/** A machine's name from a file's, such as web1 from web1.tar.gz. */
export function machineNameOf(file: string): string {
  const base = file
    .replace(/\.(tar\.gz|tar\.xz|tar\.zst|tgz)$/i, "")
    .toLowerCase()
    .replace(/[^a-z0-9-]+/g, "-")
    .replace(/^[^a-z]+/, "")
    .replace(/-+$/, "");
  return base.slice(0, 40);
}

/**
 * The first step of a new machine: what it starts from, one of the
 * templates, a copy of another machine, a VM of another hypervisor, or a
 * backup file.
 */
export function StartStep({
  machineKind,
  machines,
  templates,
  taken,
  home,
  initial,
  draft,
  onChosen,
}: {
  machineKind: Kind;
  machines: readonly Machine[];
  templates: readonly Template[];
  taken: ReadonlySet<string>;
  home: Owner;
  initial: { from?: string; clone?: string; template?: string };
  draft: Draft | null;
  onChosen: (draft: Draft) => void;
}) {
  const intl = useIntl();
  const allowed = usePermission();
  const catalog = useCatalog();
  const startWay: Way =
    initial.clone !== undefined
      ? "clone"
      : initial.from === "import" || initial.from === "backup"
        ? initial.from
        : "template";
  const [way, setWay] = useState<Way>(startWay);
  const [chosen, setChosen] = useState(() => (initial.template ? initial.template : ""));
  const [cloneOf, setCloneOf] = useState(initial.clone ?? "");
  const [snapshot, setSnapshot] = useState("");
  const [imported, setImported] = useState<Imported | null>(
    draft?.origin.kind === "import" ? draft.origin.imported : null,
  );
  const [backup, setBackup] = useState({ path: "", type: "vm" as "vm" | "container", name: "" });
  const owner = draft?.owner ?? home;
  const offered = offeredTemplates(list(catalog.data?.templates), templates);
  const sources = machines.filter((x) => !x.deletedAt);
  const source = sources.find((x) => x.id === cloneOf);
  const backupPath =
    /^\/(srv\/racksail\/vms\/imports|mnt\/racksail)\/.+\.(tar\.gz|tar\.xz|tar\.zst|tgz)$/;
  const backupReady = backupPath.test(backup.path.trim()) && /^[a-z]/.test(backup.name.trim());

  const next = () => {
    switch (way) {
      case "template": {
        const o = offered.find((x) => x.key === chosen);
        if (o) {
          const name = freeName(o.template.image?.split("/")[0] ?? o.template.name, taken);
          onChosen({
            // A built-in template's description is about the template; a
            // saved one's says what its machines are for.
            spec: specFromTemplate(o.saved ? o.template : { ...o.template, description: "" }, name),
            owner,
            origin: { kind: "template", title: o.template.name, needs: o.needs },
          });
        }
        return;
      }
      case "clone":
        if (source) {
          onChosen({
            spec: cloneSpec(
              source,
              freeName(`${source.spec.name}-copy`, taken),
              snapshot || undefined,
            ),
            owner: {
              level: source.scope.level === "account" ? "account" : "server",
              ...(source.scope.id ? { id: source.scope.id } : {}),
            },
            origin: { kind: "clone", title: source.spec.name },
          });
        }
        return;
      case "import":
        if (importReady(imported)) {
          onChosen({
            spec: { ...imported.spec, name: freeName(imported.spec.name, taken) },
            owner,
            origin: { kind: "import", imported },
          });
        }
        return;
      case "backup": {
        const vm = backup.type === "vm";
        const spec: MachineSpec = {
          name: freeName(backup.name, taken),
          type: backup.type,
          source: { type: "backup", backup: backup.path.trim() },
          cpus: 2,
          memoryMB: 2048,
          disks: [{ name: "root", sizeGB: 20 }],
          networks: [],
          ...(vm ? { firmware: { type: "uefi" } } : {}),
          state: "stopped",
        };
        onChosen({ spec, owner, origin: { kind: "backup" } });
        return;
      }
    }
  };
  const ready =
    (way === "template" && offered.some((o) => o.key === chosen)) ||
    (way === "clone" && source !== undefined) ||
    (way === "import" && importReady(imported)) ||
    (way === "backup" && backupReady);
  const canImport = allowed(`${machineKind.name}.create`);
  return (
    <div className="flex flex-col gap-6">
      <Tabs value={way} onValueChange={(v) => setWay(v as Way)} className="flex flex-col">
        <TabsList aria-label={intl.formatMessage(m("vms.wizard.from"))}>
          <TabsTrigger value="template">
            <LayoutTemplate aria-hidden="true" />
            {intl.formatMessage(m("vms.wizard.fromTemplate"))}
          </TabsTrigger>
          <TabsTrigger value="clone" disabled={sources.length === 0}>
            <Copy aria-hidden="true" />
            {intl.formatMessage(m("vms.wizard.fromClone"))}
          </TabsTrigger>
          <TabsTrigger value="import" disabled={!canImport}>
            <Import aria-hidden="true" />
            {intl.formatMessage(m("vms.wizard.fromImport"))}
          </TabsTrigger>
          <TabsTrigger value="backup">
            <FileUp aria-hidden="true" />
            {intl.formatMessage(m("vms.wizard.fromBackup"))}
          </TabsTrigger>
        </TabsList>
        <TabsContent value="template">
          <TemplatesTab saved={templates} chosen={chosen} onChoose={setChosen} />
        </TabsContent>
        <TabsContent value="clone" className="flex flex-col gap-4">
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("vms.wizard.cloneHelp"))}
          </p>
          <div className="grid gap-4 md:grid-cols-2">
            <Field label={intl.formatMessage(m("vms.wizard.cloneMachine"))}>
              <Select
                value={cloneOf}
                onValueChange={(v) => {
                  setCloneOf(v);
                  setSnapshot("");
                }}
              >
                <SelectTrigger>
                  <SelectValue placeholder={intl.formatMessage(m("vms.wizard.choose"))} />
                </SelectTrigger>
                <SelectContent>
                  {sources.map((x) => (
                    <SelectItem key={x.id} value={x.id}>
                      {x.spec.name}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </Field>
            <Field label={intl.formatMessage(m("vms.wizard.cloneSnapshot"))}>
              <Select
                value={snapshot || "now"}
                onValueChange={(v) => setSnapshot(v === "now" ? "" : v)}
                disabled={!source}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="now">
                    {intl.formatMessage(m("vms.wizard.cloneNow"))}
                  </SelectItem>
                  {list(source?.status?.snapshots).map((sn) => (
                    <SelectItem key={sn.name} value={sn.name}>
                      {sn.name}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </Field>
          </div>
        </TabsContent>
        <TabsContent value="import">
          <ImportTab owner={owner} imported={imported} onRead={setImported} />
        </TabsContent>
        <TabsContent value="backup" className="flex flex-col gap-4">
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("vms.wizard.backupHelp"))}
          </p>
          <div className="grid gap-4 md:grid-cols-2">
            <Field
              label={intl.formatMessage(m("vms.wizard.backupPath"))}
              description={intl.formatMessage(m("vms.wizard.backupPathHelp"))}
              className="md:col-span-2"
            >
              <Input
                value={backup.path}
                spellCheck={false}
                className="font-mono"
                placeholder={intl.formatMessage(m("vms.wizard.backupExample"))}
                onChange={(e) => setBackup({ ...backup, path: e.target.value })}
              />
            </Field>
            <ImportUploadField
              owner={owner}
              accept=".gz,.tgz,.xz,.zst,application/gzip"
              onKept={(path, file) =>
                setBackup((b) => ({ ...b, path, name: b.name || machineNameOf(file) }))
              }
            />
            <Field label={intl.formatMessage(m("vms.wizard.backupName"))}>
              <Input
                value={backup.name}
                spellCheck={false}
                onChange={(e) => setBackup({ ...backup, name: e.target.value })}
              />
            </Field>
            <Field label={intl.formatMessage(m("vms.wizard.backupType"))}>
              <Select
                value={backup.type}
                onValueChange={(v) => setBackup({ ...backup, type: v as "vm" | "container" })}
              >
                <SelectTrigger>
                  <SelectValue />
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="vm">{intl.formatMessage(m("vms.type.vm"))}</SelectItem>
                  <SelectItem value="container">
                    {intl.formatMessage(m("vms.type.container"))}
                  </SelectItem>
                </SelectContent>
              </Select>
            </Field>
          </div>
        </TabsContent>
      </Tabs>
      <div className="flex justify-end gap-2">
        <Button onClick={next} disabled={!ready}>
          {intl.formatMessage(m("vms.wizard.next"))}
        </Button>
      </div>
    </div>
  );
}
