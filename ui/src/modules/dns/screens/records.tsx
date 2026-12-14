import { keepPreviousData, useQuery, useQueryClient } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import {
  CircleAlert,
  FileInput,
  LayoutTemplate,
  ListPlus,
  Lock,
  Pencil,
  Plus,
  Radar,
  RotateCcw,
  Search,
  Trash2,
  TriangleAlert,
  Undo2,
} from "lucide-react";
import { type KeyboardEvent, useEffect, useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { submitChanges } from "@/app/screens/changes/api";
import { kindOfId, resourcePath, useKinds } from "@/app/screens/resources/kinds";
import { resourcesKey } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { Alert, Badge } from "@/design/components/ui/display";
import { Input, Textarea } from "@/design/components/ui/input";
import { Tooltip } from "@/design/components/ui/overlay";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { Skeleton } from "@/design/components/ui/skeleton";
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
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import { cn } from "@/lib/utils";
import {
  type DnsRecord,
  type Finding,
  lintZone,
  type RecordType,
  useZoneRecords,
  type Zone,
} from "../api";
import { m } from "../i18n";
import {
  apex,
  type DraftRecord,
  draftOf,
  findingsByRow,
  lintInput,
  newRowKey,
  pendingCounts,
  recordChanges,
  recordTypes,
  relativeName,
  rowChanged,
  valueExamples,
  withTTL,
  zoneTTL,
} from "../model";
import { DnsName, FindingLine, TypeSelect, useDnsChange } from "../parts";
import { TemplatesDialog } from "./templates";

/** How many rows show before the rest are a button away. */
const pageRows = 300;

/** A value that follows another after it stays the same for a moment, as typing pauses. */
function useSettled<T>(value: T, delay: number): T {
  const [settled, setSettled] = useState(value);
  useEffect(() => {
    const timer = setTimeout(() => setSettled(value), delay);
    return () => clearTimeout(timer);
  }, [value, delay]);
  return settled;
}

/** A record's name, with the zone it is in, wrapping between labels. */
function NameCell({ name, zone }: { name: string; zone: string }) {
  return (
    <span className="wrap-anywhere" translate="no">
      <span className="font-medium">
        <DnsName name={name} />
      </span>
      {name === apex ? null : (
        <span className="text-muted-foreground">
          .<wbr />
          <DnsName name={zone} />
        </span>
      )}
    </span>
  );
}

/**
 * The resource that keeps a record, linked when its kind has screens. A
 * hidden kind has none, as the publications that keep a mesh's records
 * don't.
 */
function KeptBy({ owner }: { owner: string }) {
  const intl = useIntl();
  const kinds = useKinds().data ?? [];
  const kind = kindOfId(kinds, owner);
  const label = intl.formatMessage(m("dns.records.keptBy"));
  return (
    <span className="inline-flex items-center gap-1 text-muted-foreground text-xs">
      <Lock className="size-3" aria-hidden="true" />
      {kind && !kind.ui.hidden ? (
        <Link
          to={resourcePath(kind, owner)}
          className="rounded-sm text-primary underline-offset-4 hover:underline focus-visible:focus-ring"
        >
          {label}
        </Link>
      ) : (
        label
      )}
    </span>
  );
}

interface RowProps {
  row: DraftRecord;
  zone: Zone;
  saved: DnsRecord | undefined;
  findings: Finding[];
  editing: boolean;
  may: { update: boolean; delete: boolean };
  onChange: (row: DraftRecord) => void;
  onEdit: (editing: boolean) => void;
  onRemove: () => void;
  onRevert: () => void;
  onCheck: () => void;
}

/** One record: as it is, or as its inputs while it's edited. */
function RecordRow({
  row,
  zone,
  saved,
  findings,
  editing,
  may,
  onChange,
  onEdit,
  onRemove,
  onRevert,
  onCheck,
}: RowProps) {
  const intl = useIntl();
  const f = useFormat();
  const isNew = !row.id;
  const changed = !isNew && rowChanged(row, saved);
  const kept = row.owner !== undefined;
  const errors = findings.some((x) => x.severity === "error");
  const keys = (event: KeyboardEvent) => {
    if (event.key === "Enter" && !(event.target instanceof HTMLTextAreaElement)) {
      event.preventDefault();
      onEdit(false);
    } else if (event.key === "Escape" && !isNew) {
      event.preventDefault();
      onRevert();
    }
  };
  const ttlText = row.ttl
    ? f.duration(row.ttl)
    : intl.formatMessage(m("dns.records.ttlZone"), { ttl: f.duration(zoneTTL(zone)) });
  const state = row.deleted ? "deleted" : isNew ? "new" : changed ? "changed" : null;
  return (
    <>
      <TableRow
        data-state={editing ? "selected" : undefined}
        className={cn(
          row.deleted && "text-muted-foreground line-through",
          findings.length > 0 && "border-b-0",
        )}
      >
        {editing ? (
          <>
            <TableCell className="min-w-40">
              <Input
                value={row.name}
                onChange={(e) => onChange({ ...row, name: e.target.value })}
                onBlur={() => onChange({ ...row, name: relativeName(row.name, zone.spec.name) })}
                onKeyDown={keys}
                aria-label={intl.formatMessage(m("dns.records.name"))}
                aria-invalid={errors || undefined}
                placeholder={apex}
                spellCheck={false}
                autoCapitalize="none"
                translate="no"
                autoFocus={isNew}
              />
            </TableCell>
            <TableCell className="w-32">
              <TypeSelect
                value={row.type}
                onChange={(type) => onChange({ ...row, type })}
                label={intl.formatMessage(m("dns.records.type"))}
              />
            </TableCell>
            <TableCell className="w-32">
              <Input
                type="number"
                min={0}
                max={2147483647}
                inputMode="numeric"
                value={row.ttl ?? ""}
                onChange={(e) => {
                  const n = Number.parseInt(e.target.value, 10);
                  onChange(withTTL(row, Number.isFinite(n) && n > 0 ? n : undefined));
                }}
                onKeyDown={keys}
                aria-label={intl.formatMessage(m("dns.records.ttlSeconds"))}
                placeholder={String(zoneTTL(zone))}
              />
            </TableCell>
            <TableCell className="min-w-64">
              {row.type === "TXT" ? (
                <Textarea
                  value={row.value}
                  onChange={(e) => onChange({ ...row, value: e.target.value })}
                  onKeyDown={keys}
                  aria-label={intl.formatMessage(m("dns.records.value"))}
                  aria-invalid={errors || undefined}
                  placeholder={valueExamples[row.type]}
                  spellCheck={false}
                  translate="no"
                  rows={2}
                  className="font-mono"
                />
              ) : (
                <Input
                  value={row.value}
                  onChange={(e) => onChange({ ...row, value: e.target.value })}
                  onKeyDown={keys}
                  aria-label={intl.formatMessage(m("dns.records.value"))}
                  aria-invalid={errors || undefined}
                  placeholder={valueExamples[row.type]}
                  spellCheck={false}
                  autoCapitalize="none"
                  translate="no"
                  className="font-mono"
                />
              )}
            </TableCell>
          </>
        ) : (
          <>
            <TableCell className="min-w-40">
              <NameCell name={row.name} zone={zone.spec.name} />
            </TableCell>
            <TableCell className="w-32">
              <Badge variant="outline" translate="no">
                {row.type}
              </Badge>
            </TableCell>
            <TableCell
              className={cn("w-32 whitespace-nowrap", !row.ttl && "text-muted-foreground")}
            >
              {ttlText}
            </TableCell>
            <TableCell className="min-w-64">
              <code className="break-all font-mono text-xs" translate="no">
                {row.value}
              </code>
              {row.comment ? <p className="text-muted-foreground text-xs">{row.comment}</p> : null}
            </TableCell>
          </>
        )}
        <TableCell className="w-56">
          <div className="flex flex-wrap items-center justify-end gap-1">
            {state ? (
              <Badge
                variant={state === "deleted" ? "danger" : state === "new" ? "success" : "info"}
              >
                {intl.formatMessage(m("dns.records.state"), { state })}
              </Badge>
            ) : null}
            {kept ? <KeptBy owner={row.owner ?? ""} /> : null}
            {row.deleted ? (
              <Button variant="ghost" size="sm" onClick={onRevert}>
                <Undo2 aria-hidden="true" />
                {intl.formatMessage(m("dns.records.restore"))}
              </Button>
            ) : (
              // The buttons stay on one line however narrow the screen, so a
              // row keeps its height; the table scrolls sideways instead.
              <div className="flex shrink-0 items-center gap-1">
                {!kept && may.update && !editing ? (
                  <Tooltip content={intl.formatMessage(m("dns.records.edit"))}>
                    <Button
                      variant="ghost"
                      size="icon-sm"
                      aria-label={intl.formatMessage(m("dns.records.editOne"), {
                        name: row.name,
                        type: row.type,
                      })}
                      onClick={() => onEdit(true)}
                    >
                      <Pencil aria-hidden="true" />
                    </Button>
                  </Tooltip>
                ) : null}
                {editing ? (
                  <Button variant="ghost" size="sm" onClick={() => onEdit(false)}>
                    {intl.formatMessage(m("dns.records.done"))}
                  </Button>
                ) : null}
                {changed ? (
                  <Tooltip content={intl.formatMessage(m("dns.records.revert"))}>
                    <Button
                      variant="ghost"
                      size="icon-sm"
                      aria-label={intl.formatMessage(m("dns.records.revert"))}
                      onClick={onRevert}
                    >
                      <RotateCcw aria-hidden="true" />
                    </Button>
                  </Tooltip>
                ) : null}
                {!isNew && !editing ? (
                  <Tooltip content={intl.formatMessage(m("dns.records.check"))}>
                    <Button
                      variant="ghost"
                      size="icon-sm"
                      aria-label={intl.formatMessage(m("dns.records.checkOne"), {
                        name: row.name,
                        type: row.type,
                      })}
                      onClick={onCheck}
                    >
                      <Radar aria-hidden="true" />
                    </Button>
                  </Tooltip>
                ) : null}
                {!kept && (isNew || may.delete) ? (
                  <Tooltip content={intl.formatMessage(m("dns.records.delete"))}>
                    <Button
                      variant="ghost"
                      size="icon-sm"
                      aria-label={intl.formatMessage(m("dns.records.deleteOne"), {
                        name: row.name,
                        type: row.type,
                      })}
                      onClick={onRemove}
                    >
                      <Trash2 aria-hidden="true" />
                    </Button>
                  </Tooltip>
                ) : null}
              </div>
            )}
          </div>
        </TableCell>
      </TableRow>
      {findings.length > 0 ? (
        <TableRow className="hover:bg-transparent">
          <TableCell colSpan={5} className="pt-0">
            <div className="flex flex-col gap-1">
              {findings.map((x) => (
                <FindingLine key={`${x.code}:${x.message}`} finding={x} />
              ))}
            </div>
          </TableCell>
        </TableRow>
      ) : null}
    </>
  );
}

/** What the linter makes of the records as they are in the editor. */
function useLint(zone: Zone, rows: readonly DraftRecord[]) {
  const api = useApi();
  const input = useMemo(() => lintInput(rows), [rows]);
  const settled = useSettled(input, 400);
  return useQuery({
    queryKey: ["dns", "lint", zone.id, settled],
    queryFn: ({ signal }) => lintZone(api, zone.id, settled, signal),
    placeholderData: keepPreviousData,
    staleTime: 30_000,
    retry: false,
  });
}

/**
 * A zone's records, edited where they are: rows change, are added and
 * are marked for deletion, the linter checks them as they are typed, and
 * all of it goes to the zone as one change, with its preview and undo.
 */
function RecordEditor({
  zone,
  saved,
  onCheck,
  openTemplates,
}: {
  zone: Zone;
  saved: DnsRecord[];
  onCheck: (name: string, type: RecordType) => void;
  openTemplates: boolean;
}) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const queryClient = useQueryClient();
  const change = useDnsChange();
  const [base, setBase] = useState(saved);
  const [rows, setRows] = useState(() => draftOf(saved));
  const [editing, setEditing] = useState<ReadonlySet<string>>(new Set());
  const [follow, setFollow] = useState(false);
  const [stale, setStale] = useState(false);
  const [query, setQuery] = useState("");
  const [type, setType] = useState<RecordType | "">("");
  const [limit, setLimit] = useState(pageRows);
  const [templates, setTemplates] = useState(openTemplates);
  const counts = useMemo(() => pendingCounts(base, rows), [base, rows]);
  const lint = useLint(zone, rows);
  const found = useMemo(() => findingsByRow(lint.data ?? []), [lint.data]);
  const byId = useMemo(() => new Map(base.map((r) => [r.id, r])), [base]);
  const may = {
    create: allowed("dns.record.create"),
    update: allowed("dns.record.update"),
    delete: allowed("dns.record.delete"),
  };

  // The saved records changed: the editor takes them while it has nothing
  // of its own, or once its own change applied, and says so otherwise.
  const pending = counts.total;
  useEffect(() => {
    if (saved === base) {
      return;
    }
    if (follow || pending === 0) {
      setBase(saved);
      setRows(draftOf(saved));
      setEditing(new Set());
      setFollow(false);
      setStale(false);
    } else {
      setStale(true);
    }
  }, [saved, base, follow, pending]);

  const update = (key: string, next: DraftRecord) =>
    setRows((list) => list.map((r) => (r.key === key ? next : r)));
  const setRowEditing = (key: string, on: boolean) =>
    setEditing((set) => {
      const next = new Set(set);
      if (on) {
        next.add(key);
      } else {
        next.delete(key);
      }
      return next;
    });
  const add = () => {
    const key = newRowKey();
    const t = type || "A";
    setRows((list) => [{ key, name: "", type: t, value: "" }, ...list]);
    setRowEditing(key, true);
  };
  const remove = (row: DraftRecord) => {
    if (!row.id) {
      setRows((list) => list.filter((r) => r.key !== row.key));
    } else {
      update(row.key, { ...row, deleted: true });
    }
    setRowEditing(row.key, false);
  };
  const revert = (row: DraftRecord) => {
    const before = row.id ? byId.get(row.id) : undefined;
    if (!before) {
      return;
    }
    const [fresh] = draftOf([before]);
    if (fresh) {
      update(row.key, fresh);
    }
    setRowEditing(row.key, false);
  };
  const discard = () => {
    setBase(saved);
    setRows(draftOf(saved));
    setEditing(new Set());
    setStale(false);
  };
  const review = () => {
    const changes = recordChanges(zone, base, rows);
    if (changes.length === 0) {
      return;
    }
    const title = intl.formatMessage(m("dns.records.changeTitle"), { zone: zone.spec.name });
    change.start({
      title,
      description: intl.formatMessage(m("dns.records.changeSummary"), counts),
      send: (options) => submitChanges(api, { title, changes }, options),
      onApplied: () => {
        setFollow(true);
        setEditing(new Set());
        void queryClient.invalidateQueries({ queryKey: resourcesKey("dns.record") });
      },
    });
  };

  const text = query.trim().toLowerCase();
  const matches = (r: DraftRecord) =>
    (!type || r.type === type) &&
    (!text ||
      r.name.toLowerCase().includes(text) ||
      r.value.toLowerCase().includes(text) ||
      r.type.toLowerCase() === text);
  // Rows being added or edited stay in view whatever the filter.
  const shown = rows.filter((r) => !r.id || editing.has(r.key) || matches(r));
  const visible = shown.slice(0, limit);
  const present = recordTypes.filter((t) => rows.some((r) => r.type === t));
  const errors = found.errors;

  return (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-end justify-between gap-3">
        <div className="flex flex-wrap items-center gap-2">
          <div className="relative">
            <Search
              className="pointer-events-none absolute start-2.5 top-1/2 size-4 -translate-y-1/2 text-muted-foreground"
              aria-hidden="true"
            />
            <Input
              type="search"
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              aria-label={intl.formatMessage(m("dns.records.search"))}
              placeholder={intl.formatMessage(m("dns.records.search"))}
              className="w-56 ps-8"
            />
          </div>
          <Select
            value={type || "all"}
            onValueChange={(v) => setType(v === "all" ? "" : (v as RecordType))}
          >
            <SelectTrigger
              aria-label={intl.formatMessage(m("dns.records.typeFilter"))}
              className="w-40"
            >
              <SelectValue />
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">{intl.formatMessage(m("dns.records.allTypes"))}</SelectItem>
              {present.map((t) => (
                <SelectItem key={t} value={t}>
                  <span translate="no">{t}</span>
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
          <LintSummary
            errors={found.errors}
            warnings={found.warnings}
            checking={lint.isFetching}
            failed={lint.isError}
          />
        </div>
        <div className="flex flex-wrap gap-2">
          {may.create ? (
            <>
              {/* Once there are changes to review, reviewing them is the view's main action. */}
              <Button variant={counts.total > 0 ? "outline" : "default"} onClick={add}>
                <Plus aria-hidden="true" />
                {intl.formatMessage(m("dns.records.add"))}
              </Button>
              <Button aria-haspopup="dialog" variant="outline" onClick={() => setTemplates(true)}>
                <LayoutTemplate aria-hidden="true" />
                {intl.formatMessage(m("dns.records.templates"))}
              </Button>
              <Button variant="outline" asChild>
                <Link to={`/dns/zones/${zone.id}/import`}>
                  <FileInput aria-hidden="true" />
                  {intl.formatMessage(m("dns.records.import"))}
                </Link>
              </Button>
            </>
          ) : null}
        </div>
      </div>

      {stale ? (
        <Alert
          tone="info"
          title={intl.formatMessage(m("dns.records.staleTitle"))}
          actions={
            <Button size="sm" variant="outline" onClick={discard}>
              {intl.formatMessage(m("dns.records.staleLoad"))}
            </Button>
          }
        >
          {intl.formatMessage(m("dns.records.staleBody"))}
        </Alert>
      ) : null}
      {found.zone.length > 0 ? (
        <Alert tone="warning" title={intl.formatMessage(m("dns.records.zoneFindings"))}>
          <div className="flex flex-col gap-1">
            {found.zone.map((x) => (
              <FindingLine key={`${x.code}:${x.name}`} finding={x} />
            ))}
          </div>
        </Alert>
      ) : null}

      {rows.length === 0 ? (
        <div className="flex flex-col items-center gap-3 rounded-lg border border-border border-dashed px-6 py-10 text-center">
          <ListPlus className="size-6 text-muted-foreground" aria-hidden="true" />
          <p className="font-semibold">{intl.formatMessage(m("dns.records.empty"))}</p>
          <p className="max-w-md text-muted-foreground text-sm">
            {intl.formatMessage(m("dns.records.emptyHelp"))}
          </p>
        </div>
      ) : (
        <Table>
          <TableCaption className="sr-only">
            {intl.formatMessage(m("dns.records.caption"), { zone: zone.spec.name })}
          </TableCaption>
          <TableHeader>
            <TableRow className="hover:bg-transparent">
              <TableHead scope="col">{intl.formatMessage(m("dns.records.name"))}</TableHead>
              <TableHead scope="col">{intl.formatMessage(m("dns.records.type"))}</TableHead>
              <TableHead scope="col">{intl.formatMessage(m("dns.records.ttl"))}</TableHead>
              <TableHead scope="col">{intl.formatMessage(m("dns.records.value"))}</TableHead>
              <TableHead scope="col" className="text-end">
                <span className="sr-only">{intl.formatMessage(m("dns.records.actions"))}</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {visible.map((row) => (
              <RecordRow
                key={row.key}
                row={row}
                zone={zone}
                saved={row.id ? byId.get(row.id) : undefined}
                findings={row.deleted ? [] : (found.rows.get(row.key) ?? [])}
                editing={editing.has(row.key) && !row.deleted}
                may={may}
                onChange={(next) => update(row.key, next)}
                onEdit={(on) => setRowEditing(row.key, on)}
                onRemove={() => remove(row)}
                onRevert={() => revert(row)}
                onCheck={() => onCheck(row.name, row.type)}
              />
            ))}
          </TableBody>
        </Table>
      )}
      {shown.length > visible.length ? (
        <Button
          variant="outline"
          className="self-center"
          onClick={() => setLimit((n) => n + pageRows)}
        >
          {intl.formatMessage(m("dns.records.more"), { count: shown.length - visible.length })}
        </Button>
      ) : rows.length > 0 && shown.length === 0 ? (
        <p className="text-center text-muted-foreground text-sm">
          {intl.formatMessage(m("dns.records.noMatches"))}
        </p>
      ) : null}

      {counts.total > 0 ? (
        <section
          className="sticky bottom-4 z-10 flex flex-wrap items-center justify-between gap-3 rounded-lg border border-border bg-popover p-4 shadow-lg"
          aria-label={intl.formatMessage(m("dns.records.pendingLabel"))}
        >
          <div className="flex flex-col gap-0.5">
            <p className="font-medium">{intl.formatMessage(m("dns.records.pending"), counts)}</p>
            {errors > 0 ? (
              <p className="text-danger text-sm">
                {intl.formatMessage(m("dns.records.fixErrors"), { count: errors })}
              </p>
            ) : (
              <p className="text-muted-foreground text-sm">
                {intl.formatMessage(m("dns.records.pendingHelp"))}
              </p>
            )}
          </div>
          <div className="flex gap-2">
            <Button variant="outline" onClick={discard}>
              {intl.formatMessage(m("dns.records.discard"))}
            </Button>
            <Button onClick={review} disabled={errors > 0 || lint.isFetching}>
              {intl.formatMessage(m("dns.records.review"))}
            </Button>
          </div>
        </section>
      ) : null}

      {templates ? (
        <TemplatesDialog zone={zone} rows={rows} onClose={() => setTemplates(false)} />
      ) : null}
      {change.dialog}
    </div>
  );
}

/** How many errors and warnings the linter found, while it checks and when it couldn't. */
function LintSummary({
  errors,
  warnings,
  checking,
  failed,
}: {
  errors: number;
  warnings: number;
  checking: boolean;
  failed: boolean;
}) {
  const intl = useIntl();
  return (
    <p className="flex items-center gap-3 text-sm" aria-live="polite">
      {failed ? (
        <span className="text-muted-foreground">{intl.formatMessage(m("dns.lint.failed"))}</span>
      ) : checking ? (
        <span className="text-muted-foreground">{intl.formatMessage(m("dns.lint.checking"))}</span>
      ) : errors + warnings === 0 ? (
        <span className="text-muted-foreground">{intl.formatMessage(m("dns.lint.clean"))}</span>
      ) : (
        <>
          {errors > 0 ? (
            <span className="inline-flex items-center gap-1">
              <CircleAlert className="size-4 text-danger" aria-hidden="true" />
              {intl.formatMessage(m("dns.lint.errors"), { count: errors })}
            </span>
          ) : null}
          {warnings > 0 ? (
            <span className="inline-flex items-center gap-1">
              <TriangleAlert className="size-4 text-warning" aria-hidden="true" />
              {intl.formatMessage(m("dns.lint.warnings"), { count: warnings })}
            </span>
          ) : null}
        </>
      )}
    </p>
  );
}

/** The records tab of a zone. */
export function RecordsTab({
  zone,
  onCheck,
  openTemplates,
}: {
  zone: Zone;
  onCheck: (name: string, type: RecordType) => void;
  openTemplates: boolean;
}) {
  const intl = useIntl();
  const records = useZoneRecords(zone.id);
  if (records.isPending) {
    return (
      <div className="flex flex-col gap-2" aria-busy="true">
        <Skeleton className="h-control-md w-full" />
        <Skeleton className="h-64 w-full" />
      </div>
    );
  }
  if (records.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("dns.records.failed"))}
        error={records.error}
        onRetry={() => void records.refetch()}
      />
    );
  }
  return (
    <RecordEditor
      zone={zone}
      saved={records.data}
      onCheck={onCheck}
      openTemplates={openTemplates}
    />
  );
}
