import { useNavigate, useSearch } from "@tanstack/react-router";
import { ChevronRight, File, Folder, History, Link2, Undo2 } from "lucide-react";
import { useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { createResource } from "@/app/screens/resources/api";
import { resourceTitle } from "@/app/screens/resources/kinds";
import { useResourceList } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { Checkbox, Switch } from "@/design/components/ui/choice";
import { Alert, Badge } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { joinDetails } from "@/design/words";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import { cn } from "@/lib/utils";
import {
  base,
  type FileEntry,
  kindNames,
  list,
  type Owner,
  type Point,
  type PointResource,
  type PointSource,
  type RestoreSpec,
  restoreAccount,
  useHomeOwner,
  useKind,
  usePointFiles,
  usePoints,
} from "./api";
import { m } from "./ids";
import {
  BackupsScreen,
  Gate,
  PathText,
  ScreenHeader,
  Section,
  SourceBadge,
  sourceMessages,
  useBackupsChange,
} from "./parts";

interface BrowserSearch {
  point?: string;
  account?: string;
  resource?: string;
  source?: PointSource;
  before?: string;
}

const sources: readonly PointSource[] = ["backup", "snapshot", "request", "change"];

/** The search of the screen's address, as the screen reads it. */
function useBrowserSearch(): BrowserSearch {
  const raw = useSearch({ strict: false }) as Record<string, unknown>;
  const text = (v: unknown) => (typeof v === "string" && v !== "" ? v : undefined);
  const source = text(raw.source);
  const out: BrowserSearch = {};
  const point = text(raw.point);
  const account = text(raw.account);
  const resource = text(raw.resource);
  const before = text(raw.before);
  if (point) out.point = point;
  if (account) out.account = account;
  if (resource) out.resource = resource;
  if (before) out.before = before;
  if (source && (sources as readonly string[]).includes(source)) out.source = source as PointSource;
  return out;
}

/** The moments to restore from, newest first. */
function PointPicker({
  points,
  selected,
  onSelect,
}: {
  points: readonly Point[];
  selected: string | undefined;
  onSelect: (id: string) => void;
}) {
  const intl = useIntl();
  const f = useFormat();
  return (
    <ul
      className="flex flex-col gap-1"
      aria-label={intl.formatMessage(m("backups.browser.points"))}
    >
      {points.map((p) => {
        const current = p.id === selected;
        return (
          <li key={p.id}>
            <button
              type="button"
              aria-current={current ? "true" : undefined}
              onClick={() => onSelect(p.id)}
              className={cn(
                "flex w-full flex-col gap-1 rounded-md border px-3 py-2 text-start focus-visible:focus-ring",
                current ? "border-primary bg-primary-subtle" : "border-transparent hover:bg-accent",
              )}
            >
              <span className="flex flex-wrap items-center gap-2">
                <span className="font-medium tabular-nums">{f.dateTime(new Date(p.time))}</span>
                <SourceBadge source={p.source} />
                {list(p.lacks).length > 0 ? (
                  <Badge variant="outline">
                    {intl.formatMessage(m("backups.browser.incomplete"))}
                  </Badge>
                ) : null}
              </span>
              <span className="text-muted-foreground text-xs">
                {joinDetails(intl, [p.reason, p.destinationName, p.originName])}
              </span>
            </button>
          </li>
        );
      })}
    </ul>
  );
}

/** The directories of a path, from its top, for the breadcrumb. */
function crumbs(dir: string): string[] {
  const parts = dir.split("/").filter(Boolean);
  return parts.map((_, i) => `/${parts.slice(0, i + 1).join("/")}`);
}

/** What a restore point holds in a directory, with what is chosen to restore. */
function Files({
  point,
  dir,
  onOpen,
  chosen,
  onChoose,
}: {
  point: Point;
  dir: string | undefined;
  onOpen: (dir: string | undefined) => void;
  chosen: ReadonlySet<string>;
  onChoose: (path: string, on: boolean) => void;
}) {
  const intl = useIntl();
  const f = useFormat();
  const files = usePointFiles(point.id, dir);
  // A dump's directory is named by its resource's ID, so it shows as the
  // dump of what it holds.
  const dumps = new Map(
    list(point.resources)
      .filter((r) => r.dumps)
      .map((r) => [
        r.dumps as string,
        intl.formatMessage(m("backups.browser.dumpOf"), { name: r.title || r.id }),
      ]),
  );
  const roots = list(point.paths)
    .concat(list(point.resources).flatMap((r) => list(r.paths)))
    .concat([...dumps.keys()])
    .sort();
  // The breadcrumb starts at the restore point's own directory the listed
  // one is in, since what is above it isn't in the point.
  const root = dir ? roots.find((r) => dir === r || dir.startsWith(`${r}/`)) : undefined;
  const trail = dir && root ? crumbs(dir).filter((c) => c.length >= root.length) : [];
  const entries = list(files.data?.entries);
  return (
    <div className="flex flex-col gap-2">
      <nav aria-label={intl.formatMessage(m("backups.browser.where"))}>
        <ol className="flex flex-wrap items-center gap-1 text-sm">
          <li>
            <button
              type="button"
              className="text-primary hover:underline focus-visible:focus-ring"
              onClick={() => onOpen(undefined)}
            >
              {intl.formatMessage(m("backups.browser.top"))}
            </button>
          </li>
          {trail.map((c) => (
            <li key={c} className="flex items-center gap-1">
              <ChevronRight
                className="size-3 text-muted-foreground rtl:rotate-180"
                aria-hidden="true"
              />
              {c === dir ? (
                <span className={cn(!dumps.has(c) && "font-mono")} aria-current="page">
                  {dumps.get(c) ?? (c.slice(c.lastIndexOf("/") + 1) || c)}
                </span>
              ) : (
                <button
                  type="button"
                  className={cn(
                    "text-primary hover:underline focus-visible:focus-ring",
                    !dumps.has(c) && "font-mono",
                  )}
                  onClick={() => onOpen(c)}
                >
                  {dumps.get(c) ?? (c === root ? c : c.slice(c.lastIndexOf("/") + 1))}
                </button>
              )}
            </li>
          ))}
        </ol>
      </nav>
      {files.isPending ? (
        <Skeleton className="h-40 w-full" />
      ) : files.isError ? (
        <ErrorState
          title={intl.formatMessage(m("backups.browser.filesFailed"))}
          error={files.error}
          onRetry={() => void files.refetch()}
        />
      ) : entries.length === 0 ? (
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("backups.browser.emptyDir"))}
        </p>
      ) : (
        <ul className="flex flex-col divide-y divide-border rounded-lg border border-border">
          {entries.map((e: FileEntry) => {
            const dirLike = e.type === "dir";
            const Icon = dirLike ? Folder : e.type === "symlink" ? Link2 : File;
            const name = dumps.get(e.path) ?? e.name;
            const mono = !dumps.has(e.path) && "font-mono";
            return (
              <li key={e.path} className="flex items-center gap-3 px-3 py-2">
                <Checkbox
                  checked={chosen.has(e.path)}
                  onCheckedChange={(on) => onChoose(e.path, on === true)}
                  aria-label={intl.formatMessage(m("backups.browser.choose"), { name })}
                />
                <Icon className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />
                {dirLike ? (
                  <button
                    type="button"
                    className={cn(
                      "min-w-0 flex-1 truncate text-start text-sm hover:underline focus-visible:focus-ring",
                      mono,
                    )}
                    onClick={() => onOpen(e.path)}
                  >
                    {name}
                  </button>
                ) : (
                  <span className={cn("min-w-0 flex-1 truncate text-sm", mono)}>{name}</span>
                )}
                <span className="text-muted-foreground text-xs tabular-nums">
                  {dirLike ? "" : f.bytes(e.size ?? 0)}
                </span>
                <span className="hidden text-muted-foreground text-xs tabular-nums sm:inline">
                  {e.mtime ? f.dateTime(new Date(e.mtime)) : ""}
                </span>
              </li>
            );
          })}
        </ul>
      )}
      {files.data?.truncated ? (
        <p className="text-muted-foreground text-xs">
          {intl.formatMessage(m("backups.browser.truncated"))}
        </p>
      ) : null}
    </div>
  );
}

// The choice of putting a resource's data back into itself.
const itself = "itself";

/** Another resource of a kind a resource's data can go into, such as a new database for a copy. */
function IntoSelect({
  resource,
  value,
  onChange,
}: {
  resource: PointResource;
  value: string;
  onChange: (id: string) => void;
}) {
  const intl = useIntl();
  const { kind } = useKind(resource.kind);
  const others = useResourceList(kind);
  const options = list(others.data?.items).filter((r) => r.id !== resource.id && !r.deletedAt);
  if (options.length === 0) {
    return null;
  }
  return (
    <Select value={value || itself} onValueChange={(v) => onChange(v === itself ? "" : v)}>
      <SelectTrigger
        className="w-auto min-w-48"
        aria-label={intl.formatMessage(m("backups.browser.into"), {
          name: resource.title || resource.id,
        })}
      >
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        <SelectItem value={itself}>
          {intl.formatMessage(m("backups.browser.intoItself"))}
        </SelectItem>
        {options.map((r) => (
          <SelectItem key={r.id} value={r.id}>
            {resourceTitle(kind, r)}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  );
}

// How much of what a backup lacks is named; the rest is counted.
const lacksShown = 20;

/** What a backup should hold but doesn't, for one that isn't complete. */
function Lacks({ point }: { point: Point }) {
  const intl = useIntl();
  const lacks = list(point.lacks);
  if (lacks.length === 0) {
    return null;
  }
  return (
    <Alert tone="warning" title={intl.formatMessage(m("backups.browser.lacks"))}>
      <p>{intl.formatMessage(m("backups.browser.lacksHelp"))}</p>
      <ul className="list-disc ps-5">
        {lacks.slice(0, lacksShown).map((l) => (
          <li key={l.resource ?? l.path ?? l.what} className="first-letter:uppercase">
            {l.what}
          </li>
        ))}
        {lacks.length > lacksShown ? (
          <li>
            {intl.formatMessage(m("backups.browser.lacksMore"), {
              count: lacks.length - lacksShown,
            })}
          </li>
        ) : null}
      </ul>
    </Alert>
  );
}

/** What a restore point holds and the restore of what is chosen of it. */
function PointDetail({ point, owner }: { point: Point; owner: Owner }) {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const allowed = usePermission();
  const change = useBackupsChange();
  const restoreKind = useKind(kindNames.restore).kind;
  const [dir, setDir] = useState<string | undefined>(undefined);
  const [chosen, setChosen] = useState<Set<string>>(new Set());
  const [resources, setResources] = useState<Map<string, string>>(new Map());
  const [elsewhere, setElsewhere] = useState(false);
  const [to, setTo] = useState("");
  const [replace, setReplace] = useState(false);
  const held = list(point.resources);
  const count = chosen.size + resources.size;
  const canRestore = allowed("backups.restore.create") && restoreKind !== undefined;
  const choose = (path: string, on: boolean) =>
    setChosen((prev) => {
      const next = new Set(prev);
      if (on) next.add(path);
      else next.delete(path);
      return next;
    });
  const restore = () => {
    if (!restoreKind) {
      return;
    }
    const spec: RestoreSpec = { point: point.id };
    if (chosen.size > 0) {
      spec.paths = [...chosen].sort();
      if (elsewhere && to.trim() !== "") {
        spec.to = to.trim();
      }
    }
    if (resources.size > 0) {
      spec.resources = [...resources].map(([id, into]) => (into ? { id, into } : { id }));
    }
    if (replace) {
      spec.replace = true;
    }
    const scope =
      point.scope.level === "account" && point.scope.id
        ? { level: "account", id: point.scope.id }
        : { level: "server" };
    change.launch({
      title: intl.formatMessage(m("backups.restore.title"), { count }),
      description: intl.formatMessage(m("backups.restore.description")),
      send: (options) => createResource(api, restoreKind, { spec, scope }, options),
      onApplied: () => void navigate({ to: `${base}/restores` }),
    });
  };
  const wholeAccount =
    point.manifest && point.scope.level === "account" && point.scope.id
      ? point.scope.id
      : undefined;
  return (
    <div className="flex flex-col gap-5">
      <div className="flex flex-col gap-1">
        <h2 className="font-semibold text-lg">{intl.formatMessage(m("backups.browser.holds"))}</h2>
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("backups.browser.holdsHelp"))}
        </p>
      </div>
      <Lacks point={point} />
      {held.length > 0 ? (
        <Section title={intl.formatMessage(m("backups.browser.resources"))}>
          <ul className="flex flex-col gap-2">
            {held.map((r) => (
              <li
                key={r.id}
                className="flex flex-wrap items-center gap-3 rounded-md border border-border px-3 py-2"
              >
                <Checkbox
                  checked={resources.has(r.id)}
                  onCheckedChange={(on) =>
                    setResources((prev) => {
                      const next = new Map(prev);
                      if (on === true) next.set(r.id, "");
                      else next.delete(r.id);
                      return next;
                    })
                  }
                  aria-label={intl.formatMessage(m("backups.browser.choose"), {
                    name: r.title || r.id,
                  })}
                />
                <span className="flex min-w-0 flex-1 flex-col">
                  <span className="font-medium">{r.title || r.id}</span>
                  <span className="text-muted-foreground text-xs">
                    {r.dumps
                      ? intl.formatMessage(m("backups.browser.dump"))
                      : intl.formatMessage(m("backups.browser.files"), {
                          count: list(r.paths).length,
                        })}
                  </span>
                </span>
                {resources.has(r.id) ? (
                  <IntoSelect
                    resource={r}
                    value={resources.get(r.id) ?? ""}
                    onChange={(into) => setResources((prev) => new Map(prev).set(r.id, into))}
                  />
                ) : null}
              </li>
            ))}
          </ul>
        </Section>
      ) : null}
      <Section title={intl.formatMessage(m("backups.browser.filesTitle"))}>
        <Files point={point} dir={dir} onOpen={setDir} chosen={chosen} onChoose={choose} />
      </Section>
      {canRestore ? (
        <div className="flex flex-col gap-4 rounded-lg border border-border p-4">
          <div className="flex items-center gap-3">
            <Switch id="restore-replace" checked={replace} onCheckedChange={setReplace} />
            <Label htmlFor="restore-replace" className="flex flex-col items-start gap-0.5">
              <span>{intl.formatMessage(m("backups.restore.replace"))}</span>
              <span className="font-normal text-muted-foreground text-xs">
                {intl.formatMessage(m("backups.restore.replaceHelp"))}
              </span>
            </Label>
          </div>
          {chosen.size > 0 ? (
            <div className="flex flex-col gap-3">
              <div className="flex items-center gap-3">
                <Switch id="restore-elsewhere" checked={elsewhere} onCheckedChange={setElsewhere} />
                <Label htmlFor="restore-elsewhere">
                  {intl.formatMessage(m("backups.restore.elsewhere"))}
                </Label>
              </div>
              {elsewhere ? (
                <Field
                  label={intl.formatMessage(m("backups.restore.to"))}
                  description={intl.formatMessage(
                    owner.level === "account"
                      ? m("backups.restore.toAccountHelp")
                      : m("backups.restore.toHelp"),
                  )}
                >
                  <Input
                    value={to}
                    onChange={(e) => setTo(e.target.value)}
                    placeholder="/srv/racksail/accounts/acme/restored"
                    translate="no"
                    className="font-mono"
                  />
                </Field>
              ) : null}
            </div>
          ) : null}
          <div className="flex flex-wrap items-center justify-between gap-3">
            <p className="text-muted-foreground text-sm" aria-live="polite">
              {count === 0
                ? intl.formatMessage(m("backups.restore.chooseFirst"))
                : intl.formatMessage(m("backups.restore.chosen"), { count })}
            </p>
            <div className="flex flex-wrap gap-2">
              {wholeAccount && allowed("backups.restore.create") ? (
                <Button
                  aria-haspopup="dialog"
                  variant="outline"
                  onClick={() =>
                    change.launch({
                      title: intl.formatMessage(m("backups.restore.accountTitle")),
                      description: intl.formatMessage(m("backups.restore.accountHelp")),
                      send: (options) => restoreAccount(api, wholeAccount, point.id, options),
                      onApplied: () => void navigate({ to: `${base}/restores` }),
                    })
                  }
                >
                  <Undo2 aria-hidden="true" />
                  {intl.formatMessage(m("backups.restore.account"))}
                </Button>
              ) : null}
              <Button
                disabled={count === 0 || (elsewhere && chosen.size > 0 && to.trim() === "")}
                onClick={restore}
              >
                <History aria-hidden="true" />
                {intl.formatMessage(m("backups.restore.start"), { count })}
              </Button>
            </div>
          </div>
        </div>
      ) : null}
      {change.dialog}
    </div>
  );
}

function Browser() {
  const intl = useIntl();
  const navigate = useNavigate();
  const home = useHomeOwner();
  const search = useBrowserSearch();
  const owner = home;
  const [before, setBefore] = useState(search.before ?? "");
  const query = useMemo(
    () => ({
      owner,
      ...(search.account && owner.level === "server" ? { account: search.account } : {}),
      ...(search.resource ? { resource: search.resource } : {}),
      ...(search.source ? { source: search.source } : {}),
      ...(search.before ? { before: search.before } : {}),
      limit: 100,
    }),
    [owner, search.account, search.resource, search.source, search.before],
  );
  const points = usePoints(query);
  const items = list(points.data?.points);
  const selected = items.find((p) => p.id === search.point) ?? items[0];
  const go = (next: Partial<BrowserSearch>) =>
    void navigate({
      to: `${base}/restore`,
      search: { ...search, ...next } as Record<string, string>,
      replace: true,
    });
  return (
    <Gate
      pending={points.isPending}
      error={points.error}
      failed={intl.formatMessage(m("backups.browser.failed"))}
      onRetry={() => void points.refetch()}
    >
      <div className="mx-auto flex max-w-6xl flex-col gap-6">
        <ScreenHeader
          title={intl.formatMessage(m("backups.browser.title"))}
          description={intl.formatMessage(m("backups.browser.description"))}
          back={{ to: base, label: intl.formatMessage(m("backups.overview.title")) }}
        />
        <div className="flex flex-wrap items-end gap-3">
          <fieldset className="flex flex-wrap gap-1">
            <legend className="sr-only">{intl.formatMessage(m("backups.browser.kind"))}</legend>
            <Button
              size="sm"
              variant={search.source ? "ghost" : "secondary"}
              aria-pressed={!search.source}
              onClick={() => go({ source: undefined, point: undefined })}
            >
              {intl.formatMessage(m("backups.browser.all"))}
            </Button>
            {sources.map((s) => (
              <Button
                key={s}
                size="sm"
                variant={search.source === s ? "secondary" : "ghost"}
                aria-pressed={search.source === s}
                onClick={() => go({ source: s, point: undefined })}
              >
                {intl.formatMessage(sourceMessages[s])}
              </Button>
            ))}
          </fieldset>
          <Form
            className="flex items-end gap-2"
            onSubmit={(e) => {
              e.preventDefault();
              const at = before ? new Date(before) : undefined;
              go({
                before: at && !Number.isNaN(at.getTime()) ? at.toISOString() : undefined,
                point: undefined,
              });
            }}
          >
            <Field label={intl.formatMessage(m("backups.browser.before"))}>
              <Input
                type="datetime-local"
                value={before}
                onChange={(e) => setBefore(e.target.value)}
              />
            </Field>
            <Button type="submit" variant="outline">
              {intl.formatMessage(m("backups.browser.go"))}
            </Button>
          </Form>
          {search.resource || search.account ? (
            <Badge variant="outline">
              {intl.formatMessage(m("backups.browser.narrowed"))}
              <button
                type="button"
                className="ms-1 underline focus-visible:focus-ring"
                onClick={() => go({ resource: undefined, account: undefined, point: undefined })}
              >
                {intl.formatMessage(m("backups.browser.showAll"))}
              </button>
            </Badge>
          ) : null}
        </div>
        {items.length === 0 ? (
          <EmptyState
            icon={History}
            title={intl.formatMessage(m("backups.browser.empty"))}
            description={intl.formatMessage(m("backups.browser.emptyHelp"))}
          />
        ) : (
          <div className="grid gap-6 lg:grid-cols-[18rem_1fr]">
            <div className="flex flex-col gap-2">
              <PointPicker
                points={items}
                selected={selected?.id}
                onSelect={(id) => go({ point: id })}
              />
              {points.data?.next ? (
                <Alert tone="info">{intl.formatMessage(m("backups.browser.more"))}</Alert>
              ) : null}
            </div>
            {selected ? (
              <div className="flex min-w-0 flex-col gap-2">
                <p className="text-muted-foreground text-sm">
                  {intl.formatMessage(m("backups.browser.from"))} <PathText path={selected.id} />
                </p>
                <PointDetail key={selected.id} point={selected} owner={owner} />
              </div>
            ) : null}
          </div>
        )}
      </div>
    </Gate>
  );
}

export default function BackupsBrowser() {
  return (
    <BackupsScreen>
      <Browser />
    </BackupsScreen>
  );
}
