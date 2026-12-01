import { useNavigate, useSearch } from "@tanstack/react-router";
import {
  Archive,
  ArchiveRestore,
  ChevronRight,
  Copy,
  Download,
  Ellipsis,
  Eye,
  File,
  FileArchive,
  FileDiff,
  FilePlus,
  FileText,
  Folder,
  FolderOpen,
  FolderPlus,
  House,
  Link2,
  Lock,
  Move,
  Pencil,
  RotateCcw,
  Search,
  SquareTerminal,
  Trash2,
  Upload,
} from "lucide-react";
import { type FormEvent, useId, useRef, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { usePageTitle } from "@/app/page-title";
import { Button } from "@/design/components/ui/button";
import { Checkbox } from "@/design/components/ui/choice";
import { ConfirmDialog } from "@/design/components/ui/confirm-dialog";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/design/components/ui/dialog";
import { Badge, Progress } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Input } from "@/design/components/ui/input";
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuTrigger,
} from "@/design/components/ui/menu";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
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
import { useFormat } from "@/lib/format";
import { AccountSelect } from "../account-select";
import {
  baseName,
  changePermissions,
  compress,
  copyEntries,
  deleteForGood,
  downloadUrl,
  type Entry,
  emptyTrash,
  extract,
  isArchive,
  join,
  makeFolder,
  moveEntries,
  octal,
  parentOf,
  paths,
  previewKind,
  renameEntry,
  restore,
  saveText,
  symbolic,
  trash,
  uploadFile,
  useSearch as useFileSearch,
  useListing,
  useRefreshFiles,
  useTrash,
} from "../api";
import { FilesPage, FilesScreen, ListSkeleton, m, useAccountChoice, useFailure } from "../parts";
import { Preview } from "./preview";

/** What a dialog of the file manager asks for. */
type Asking =
  | { what: "folder" | "file" }
  | { what: "rename"; entry: Entry }
  | { what: "move" | "copy"; entries: Entry[] }
  | { what: "permissions"; entries: Entry[] }
  | { what: "compress"; entries: Entry[] }
  | { what: "extract"; entry: Entry }
  | { what: "delete"; entries: Entry[] };

/** An upload as it goes. */
interface Uploading {
  name: string;
  sent: number;
  total: number;
}

/** The file manager: an account's files, as its own user sees them. */
export function FileBrowser({
  account,
  embedded,
  start = "",
}: {
  account: { id: string; slug: string };
  /** Shown inside another screen, such as an account's tab. */
  embedded?: boolean;
  /** The folder an embedded file manager opens in, such as a site's. */
  start?: string;
}) {
  const intl = useIntl();
  const api = useApi();
  const format = useFormat();
  const allowed = usePermission();
  const navigate = useNavigate();
  const failed = useFailure();
  const refresh = useRefreshFiles();
  const search = useSearch({ strict: false }) as { path?: unknown; view?: unknown; q?: unknown };
  const [localPath, setLocalPath] = useState(start);
  const [localView, setLocalView] = useState<"files" | "trash">("files");
  const path = embedded ? localPath : typeof search.path === "string" ? search.path : "";
  const view = embedded ? localView : search.view === "trash" ? "trash" : "files";
  const [query, setQuery] = useState(typeof search.q === "string" ? search.q : "");
  const [asked, setAsked] = useState("");
  const [inText, setInText] = useState(false);
  const [selected, setSelected] = useState<ReadonlySet<string>>(new Set());
  const [asking, setAsking] = useState<Asking | null>(null);
  const [previewing, setPreviewing] = useState<Entry | null>(null);
  const [uploads, setUploads] = useState<Uploading[]>([]);
  const fileInput = useRef<HTMLInputElement>(null);
  const writable = allowed("files.file.write");
  const listing = useListing(account.id, path);
  const trashed = useTrash(account.id, view === "trash");
  const found = useFileSearch(account.id, path, inText ? "" : asked, inText ? asked : "");

  const go = (next: { path?: string; view?: "files" | "trash" }) => {
    setSelected(new Set());
    setAsked("");
    if (embedded) {
      if (next.path !== undefined) {
        setLocalPath(next.path);
      }
      setLocalView(next.view ?? "files");
      return;
    }
    void navigate({
      to: ".",
      search: (prev: Record<string, unknown>) => ({
        ...prev,
        path: next.path ?? path,
        view: next.view === "trash" ? "trash" : undefined,
      }),
    });
  };
  const done = async (message: string) => {
    toast.success(message);
    setSelected(new Set());
    await refresh(account.id);
  };
  const run = async <T,>(work: () => Promise<T>, message: string | ((result: T) => string)) => {
    try {
      const result = await work();
      await done(typeof message === "function" ? message(result) : message);
    } catch (error) {
      failed(error);
    }
  };
  const openEntry = (entry: Entry) => {
    if (entry.type === "folder") {
      go({ path: entry.path });
      return;
    }
    if (entry.type !== "file") {
      return;
    }
    const kind = previewKind(entry.name);
    if (kind === "text" || kind === "none") {
      void navigate({ to: paths.edit, search: { account: account.id, path: entry.path } });
    } else {
      setPreviewing(entry);
    }
  };
  const upload = async (files: FileList | null) => {
    if (!files || files.length === 0) {
      return;
    }
    for (const file of Array.from(files)) {
      const target = join(path, file.name);
      setUploads((now) => [...now, { name: file.name, sent: 0, total: file.size }]);
      try {
        await uploadFile(api, account.id, target, file, false, (sent, total) =>
          setUploads((now) => now.map((u) => (u.name === file.name ? { ...u, sent, total } : u))),
        );
        toast.success(intl.formatMessage(m("files.browser.uploaded"), { name: file.name }));
      } catch (error) {
        failed(error);
      } finally {
        setUploads((now) => now.filter((u) => u.name !== file.name));
      }
    }
    await refresh(account.id);
  };

  const entries = listing.data?.entries ?? [];
  const chosen = entries.filter((e) => selected.has(e.path));
  const crumbs = path === "" ? [] : path.split("/");
  const toggle = (entry: Entry) =>
    setSelected((now) => {
      const next = new Set(now);
      if (next.has(entry.path)) {
        next.delete(entry.path);
      } else {
        next.add(entry.path);
      }
      return next;
    });

  const content = (
    <div className="flex flex-col gap-4">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <nav aria-label={intl.formatMessage(m("files.browser.where"))}>
          <ol className="flex flex-wrap items-center gap-1 text-sm">
            <li>
              <Button variant="ghost" size="sm" onClick={() => go({ path: "" })}>
                <House aria-hidden="true" />
                <span translate="no">{account.slug}</span>
              </Button>
            </li>
            {crumbs.map((part, i) => {
              const to = crumbs.slice(0, i + 1).join("/");
              return (
                <li key={to} className="flex items-center gap-1">
                  <ChevronRight className="size-4 text-muted-foreground" aria-hidden="true" />
                  <Button
                    variant="ghost"
                    size="sm"
                    aria-current={i === crumbs.length - 1 ? "page" : undefined}
                    onClick={() => go({ path: to })}
                  >
                    <span translate="no">{part}</span>
                  </Button>
                </li>
              );
            })}
          </ol>
        </nav>
        <div className="flex flex-wrap gap-2">
          {writable && view === "files" ? (
            <>
              <Button onClick={() => fileInput.current?.click()}>
                <Upload aria-hidden="true" />
                {intl.formatMessage(m("files.browser.upload"))}
              </Button>
              <input
                ref={fileInput}
                type="file"
                multiple
                className="sr-only"
                tabIndex={-1}
                aria-hidden="true"
                onChange={(e) => {
                  void upload(e.target.files);
                  e.target.value = "";
                }}
              />
              <Button
                aria-haspopup="dialog"
                variant="outline"
                onClick={() => setAsking({ what: "folder" })}
              >
                <FolderPlus aria-hidden="true" />
                {intl.formatMessage(m("files.browser.newFolder"))}
              </Button>
              <Button
                aria-haspopup="dialog"
                variant="outline"
                onClick={() => setAsking({ what: "file" })}
              >
                <FilePlus aria-hidden="true" />
                {intl.formatMessage(m("files.browser.newFile"))}
              </Button>
            </>
          ) : null}
          {allowed("files.shell.terminal") && view === "files" ? (
            <Button
              variant="ghost"
              onClick={() =>
                void navigate({ to: paths.terminal, search: { account: account.id, dir: path } })
              }
            >
              <SquareTerminal aria-hidden="true" />
              {intl.formatMessage(m("files.browser.terminalHere"))}
            </Button>
          ) : null}
          <Button
            variant={view === "trash" ? "secondary" : "ghost"}
            aria-pressed={view === "trash"}
            onClick={() => go({ view: view === "trash" ? "files" : "trash" })}
          >
            <Trash2 aria-hidden="true" />
            {intl.formatMessage(m("files.browser.trash"))}
          </Button>
        </div>
      </div>

      {view === "files" ? (
        <search>
          <form
            className="flex flex-wrap items-end gap-2"
            onSubmit={(e: FormEvent) => {
              e.preventDefault();
              setAsked(query.trim());
            }}
          >
            <Field
              label={intl.formatMessage(m("files.browser.search"))}
              className="min-w-64 flex-1"
            >
              {(control) => (
                <Input
                  {...control}
                  type="search"
                  value={query}
                  placeholder={intl.formatMessage(m("files.browser.searchPlaceholder"))}
                  onChange={(e) => setQuery(e.target.value)}
                />
              )}
            </Field>
            <Select value={inText ? "text" : "name"} onValueChange={(v) => setInText(v === "text")}>
              <SelectTrigger
                className="w-48"
                aria-label={intl.formatMessage(m("files.browser.searchIn"))}
              >
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="name">
                  {intl.formatMessage(m("files.browser.byName"))}
                </SelectItem>
                <SelectItem value="text">
                  {intl.formatMessage(m("files.browser.byText"))}
                </SelectItem>
              </SelectContent>
            </Select>
            <Button type="submit" variant="outline">
              <Search aria-hidden="true" />
              {intl.formatMessage(m("files.browser.find"))}
            </Button>
            {asked ? (
              <Button
                type="button"
                variant="ghost"
                onClick={() => {
                  setAsked("");
                  setQuery("");
                }}
              >
                {intl.formatMessage(m("files.browser.clearSearch"))}
              </Button>
            ) : null}
          </form>
        </search>
      ) : null}

      {uploads.length > 0 ? (
        <ul
          className="flex flex-col gap-2"
          aria-label={intl.formatMessage(m("files.browser.uploads"))}
        >
          {uploads.map((u) => (
            <li key={u.name} className="flex flex-col gap-1 text-sm">
              <span>
                {intl.formatMessage(m("files.browser.uploading"), {
                  name: u.name,
                  sent: format.bytes(u.sent, { binary: true }),
                  total: format.bytes(u.total, { binary: true }),
                })}
              </span>
              <Progress value={u.total > 0 ? (u.sent * 100) / u.total : 100} />
            </li>
          ))}
        </ul>
      ) : null}

      {writable && chosen.length > 0 && view === "files" ? (
        <div className="flex flex-wrap items-center gap-2 rounded-md border border-border bg-muted px-3 py-2">
          <span className="text-sm">
            {intl.formatMessage(m("files.browser.selected"), { count: chosen.length })}
          </span>
          <Button
            aria-haspopup="dialog"
            size="sm"
            variant="ghost"
            onClick={() => setAsking({ what: "move", entries: chosen })}
          >
            <Move aria-hidden="true" />
            {intl.formatMessage(m("files.action.move"))}
          </Button>
          <Button
            aria-haspopup="dialog"
            size="sm"
            variant="ghost"
            onClick={() => setAsking({ what: "copy", entries: chosen })}
          >
            <Copy aria-hidden="true" />
            {intl.formatMessage(m("files.action.copy"))}
          </Button>
          <Button
            aria-haspopup="dialog"
            size="sm"
            variant="ghost"
            onClick={() => setAsking({ what: "compress", entries: chosen })}
          >
            <Archive aria-hidden="true" />
            {intl.formatMessage(m("files.action.compress"))}
          </Button>
          <Button
            aria-haspopup="dialog"
            size="sm"
            variant="ghost"
            onClick={() => setAsking({ what: "permissions", entries: chosen })}
          >
            <Lock aria-hidden="true" />
            {intl.formatMessage(m("files.action.permissions"))}
          </Button>
          <Button
            aria-haspopup="dialog"
            size="sm"
            variant="ghost"
            onClick={() => setAsking({ what: "delete", entries: chosen })}
          >
            <Trash2 aria-hidden="true" />
            {intl.formatMessage(m("files.action.delete"))}
          </Button>
        </div>
      ) : null}

      {view === "trash" ? (
        <TrashView
          account={account.id}
          writable={writable}
          trash={trashed}
          onRestore={(item) =>
            void run(
              () => restore(api, account.id, item),
              intl.formatMessage(m("files.trash.restored")),
            )
          }
          onDelete={(item) =>
            void run(
              () => deleteForGood(api, account.id, item),
              intl.formatMessage(m("files.trash.deleted")),
            )
          }
          onEmpty={() =>
            void run(
              () => emptyTrash(api, account.id),
              (emptied) =>
                emptied.kept
                  ? intl.formatMessage(m("files.trash.kept"), { count: emptied.kept })
                  : intl.formatMessage(m("files.trash.emptied")),
            )
          }
        />
      ) : asked ? (
        <SearchResults
          found={found}
          onOpen={(entry) => openEntry(entry)}
          onRetry={() => void found.refetch()}
        />
      ) : listing.isPending ? (
        <ListSkeleton />
      ) : listing.isError ? (
        <ErrorState
          title={intl.formatMessage(m("files.browser.loadFailed"))}
          error={listing.error}
          onRetry={() => void listing.refetch()}
        />
      ) : entries.length === 0 ? (
        <EmptyState
          icon={FolderOpen}
          title={intl.formatMessage(m("files.browser.empty"))}
          description={intl.formatMessage(
            writable ? m("files.browser.emptyHelp") : m("files.browser.emptyReadOnly"),
          )}
        />
      ) : (
        <Table>
          <TableHeader>
            <TableRow>
              {writable ? (
                <TableHead className="w-10">
                  <Checkbox
                    aria-label={intl.formatMessage(m("files.browser.selectAll"))}
                    checked={chosen.length === entries.length}
                    onCheckedChange={(on) =>
                      setSelected(on ? new Set(entries.map((e) => e.path)) : new Set())
                    }
                  />
                </TableHead>
              ) : null}
              <TableHead>{intl.formatMessage(m("files.browser.name"))}</TableHead>
              <TableHead className="text-end">
                {intl.formatMessage(m("files.browser.size"))}
              </TableHead>
              <TableHead>{intl.formatMessage(m("files.browser.modified"))}</TableHead>
              <TableHead>{intl.formatMessage(m("files.browser.permissions"))}</TableHead>
              <TableHead>
                <span className="sr-only">{intl.formatMessage(m("files.browser.actions"))}</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {entries.map((entry) => (
              <TableRow
                key={entry.path}
                data-state={selected.has(entry.path) ? "selected" : undefined}
              >
                {writable ? (
                  <TableCell>
                    <Checkbox
                      aria-label={intl.formatMessage(m("files.browser.select"), {
                        name: entry.name,
                      })}
                      checked={selected.has(entry.path)}
                      onCheckedChange={() => toggle(entry)}
                    />
                  </TableCell>
                ) : null}
                <TableCell>
                  <button
                    type="button"
                    className="flex items-center gap-2 text-start hover:underline focus-visible:underline"
                    onClick={() => openEntry(entry)}
                    disabled={entry.type === "other" || entry.type === "link"}
                  >
                    <EntryIcon entry={entry} />
                    <span className="break-all" translate="no">
                      {entry.name}
                    </span>
                  </button>
                  {entry.type === "link" ? (
                    <span className="ms-6 block text-muted-foreground text-xs">
                      {intl.formatMessage(m("files.browser.linkTo"), { target: entry.link ?? "" })}
                    </span>
                  ) : null}
                </TableCell>
                <TableCell className="text-end tabular-nums">
                  {entry.type === "file" ? format.bytes(entry.size, { binary: true }) : ""}
                </TableCell>
                <TableCell>
                  <time dateTime={entry.modTime} title={format.dateTime(new Date(entry.modTime))}>
                    {format.relative(new Date(entry.modTime))}
                  </time>
                </TableCell>
                <TableCell>
                  <span className="font-mono text-xs" title={octal(entry.mode)} translate="no">
                    {symbolic(entry.mode)}
                  </span>
                  {!entry.writable && entry.type !== "link" ? (
                    <Badge variant="outline" className="ms-2">
                      {intl.formatMessage(m("files.browser.readOnly"))}
                    </Badge>
                  ) : null}
                </TableCell>
                <TableCell className="text-end">
                  <EntryMenu
                    account={account.id}
                    entry={entry}
                    writable={writable}
                    onOpen={() => openEntry(entry)}
                    onPreview={() => setPreviewing(entry)}
                    onAsk={setAsking}
                    onTerminal={() =>
                      void navigate({
                        to: paths.terminal,
                        search: { account: account.id, dir: entry.path },
                      })
                    }
                    onCompare={() =>
                      void navigate({
                        to: paths.edit,
                        search: { account: account.id, path: entry.path, compare: true },
                      })
                    }
                    terminal={allowed("files.shell.terminal")}
                  />
                </TableCell>
              </TableRow>
            ))}
          </TableBody>
        </Table>
      )}
      {listing.data?.truncated ? (
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("files.browser.truncated"))}
        </p>
      ) : null}

      <Ask
        asking={asking}
        path={path}
        onClose={() => setAsking(null)}
        onFolder={(name) =>
          run(
            () => makeFolder(api, account.id, join(path, name)),
            intl.formatMessage(m("files.browser.folderMade"), { name }),
          )
        }
        onFile={async (name) => {
          try {
            await saveText(api, account.id, { path: join(path, name), content: "", create: true });
            void navigate({
              to: paths.edit,
              search: { account: account.id, path: join(path, name) },
            });
          } catch (error) {
            failed(error);
          }
        }}
        onRename={(entry, name) =>
          run(
            () => renameEntry(api, account.id, entry.path, name),
            intl.formatMessage(m("files.browser.renamed"), { name }),
          )
        }
        onMove={(entries, to) =>
          run(
            () =>
              moveEntries(
                api,
                account.id,
                entries.map((e) => e.path),
                to,
              ),
            intl.formatMessage(m("files.browser.moved"), { count: entries.length }),
          )
        }
        onCopy={(entries, to) =>
          run(
            () =>
              copyEntries(
                api,
                account.id,
                entries.map((e) => e.path),
                to,
              ),
            intl.formatMessage(m("files.browser.copied"), { count: entries.length }),
          )
        }
        onPermissions={(entries, mode, recursive) =>
          run(
            async () => {
              const paths = entries.map((e) => e.path);
              if (!recursive) {
                return changePermissions(api, account.id, { paths, mode });
              }
              // Files lose their execute bits and folders get one wherever
              // they can be read, the way people fix a site's permissions.
              const fileMode = mode & 0o666;
              const dirMode = mode | ((mode & 0o444) >> 2);
              const folders = entries.filter((e) => e.type === "folder").map((e) => e.path);
              const others = entries.filter((e) => e.type !== "folder").map((e) => e.path);
              if (others.length > 0) {
                await changePermissions(api, account.id, { paths: others, mode: fileMode });
              }
              return changePermissions(api, account.id, {
                paths: folders,
                mode: dirMode,
                recursive: true,
                fileMode,
                dirMode,
              });
            },
            intl.formatMessage(m("files.browser.permissionsChanged")),
          )
        }
        onCompress={(entries, name, fmt) =>
          run(
            () =>
              compress(api, account.id, {
                dir: path,
                names: entries.map((e) => e.name),
                dest: join(path, name),
                format: fmt,
              }),
            intl.formatMessage(m("files.browser.compressed"), { name }),
          )
        }
        onExtract={(entry, dest) =>
          run(
            () => extract(api, account.id, { archive: entry.path, dest }),
            intl.formatMessage(m("files.browser.extracted"), { name: entry.name }),
          )
        }
        onDelete={(entries) =>
          run(
            () =>
              trash(
                api,
                account.id,
                entries.map((e) => e.path),
              ),
            intl.formatMessage(m("files.browser.deleted"), { count: entries.length }),
          )
        }
      />
      {previewing ? (
        <Preview
          account={account.id}
          entry={previewing}
          onClose={() => setPreviewing(null)}
          onEdit={() =>
            void navigate({
              to: paths.edit,
              search: { account: account.id, path: previewing.path },
            })
          }
        />
      ) : null}
    </div>
  );
  return content;
}

function EntryIcon({ entry }: { entry: Entry }) {
  const Icon =
    entry.type === "folder"
      ? Folder
      : entry.type === "link"
        ? Link2
        : isArchive(entry.name)
          ? FileArchive
          : previewKind(entry.name) === "text"
            ? FileText
            : File;
  return <Icon className="size-4 shrink-0 text-muted-foreground" aria-hidden="true" />;
}

/** What can be done with one entry. */
function EntryMenu({
  account,
  entry,
  writable,
  terminal,
  onOpen,
  onPreview,
  onAsk,
  onTerminal,
  onCompare,
}: {
  account: string;
  entry: Entry;
  writable: boolean;
  terminal: boolean;
  onOpen: () => void;
  onPreview: () => void;
  onAsk: (asking: Asking) => void;
  onTerminal: () => void;
  onCompare: () => void;
}) {
  const intl = useIntl();
  const kind = previewKind(entry.name);
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <Button
          variant="ghost"
          size="icon-sm"
          aria-label={intl.formatMessage(m("files.browser.actionsFor"), { name: entry.name })}
        >
          <Ellipsis aria-hidden="true" />
        </Button>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        {entry.type === "folder" ? (
          <DropdownMenuItem onSelect={onOpen}>
            <FolderOpen aria-hidden="true" />
            {intl.formatMessage(m("files.action.open"))}
          </DropdownMenuItem>
        ) : null}
        {entry.type === "file" ? (
          <>
            <DropdownMenuItem onSelect={onOpen}>
              <Pencil aria-hidden="true" />
              {intl.formatMessage(entry.writable ? m("files.action.edit") : m("files.action.view"))}
            </DropdownMenuItem>
            {kind !== "none" && kind !== "text" ? (
              <DropdownMenuItem onSelect={onPreview}>
                <Eye aria-hidden="true" />
                {intl.formatMessage(m("files.action.preview"))}
              </DropdownMenuItem>
            ) : null}
            <DropdownMenuItem asChild>
              <a href={downloadUrl(account, entry.path)} download={entry.name}>
                <Download aria-hidden="true" />
                {intl.formatMessage(m("files.action.download"))}
              </a>
            </DropdownMenuItem>
            <DropdownMenuItem onSelect={onCompare}>
              <FileDiff aria-hidden="true" />
              {intl.formatMessage(m("files.action.compare"))}
            </DropdownMenuItem>
          </>
        ) : null}
        {entry.type === "folder" && terminal ? (
          <DropdownMenuItem onSelect={onTerminal}>
            <SquareTerminal aria-hidden="true" />
            {intl.formatMessage(m("files.action.terminal"))}
          </DropdownMenuItem>
        ) : null}
        {writable ? (
          <>
            <DropdownMenuSeparator />
            <DropdownMenuItem onSelect={() => onAsk({ what: "rename", entry })}>
              <Pencil aria-hidden="true" />
              {intl.formatMessage(m("files.action.rename"))}
            </DropdownMenuItem>
            <DropdownMenuItem onSelect={() => onAsk({ what: "move", entries: [entry] })}>
              <Move aria-hidden="true" />
              {intl.formatMessage(m("files.action.move"))}
            </DropdownMenuItem>
            <DropdownMenuItem onSelect={() => onAsk({ what: "copy", entries: [entry] })}>
              <Copy aria-hidden="true" />
              {intl.formatMessage(m("files.action.copy"))}
            </DropdownMenuItem>
            <DropdownMenuItem onSelect={() => onAsk({ what: "permissions", entries: [entry] })}>
              <Lock aria-hidden="true" />
              {intl.formatMessage(m("files.action.permissions"))}
            </DropdownMenuItem>
            <DropdownMenuItem onSelect={() => onAsk({ what: "compress", entries: [entry] })}>
              <Archive aria-hidden="true" />
              {intl.formatMessage(m("files.action.compress"))}
            </DropdownMenuItem>
            {entry.type === "file" && isArchive(entry.name) ? (
              <DropdownMenuItem onSelect={() => onAsk({ what: "extract", entry })}>
                <ArchiveRestore aria-hidden="true" />
                {intl.formatMessage(m("files.action.extract"))}
              </DropdownMenuItem>
            ) : null}
            <DropdownMenuSeparator />
            <DropdownMenuItem onSelect={() => onAsk({ what: "delete", entries: [entry] })}>
              <Trash2 aria-hidden="true" />
              {intl.formatMessage(m("files.action.delete"))}
            </DropdownMenuItem>
          </>
        ) : null}
      </DropdownMenuContent>
    </DropdownMenu>
  );
}

/** The trash: what was deleted, to restore or delete for good. */
function TrashView({
  account,
  writable,
  trash: items,
  onRestore,
  onDelete,
  onEmpty,
}: {
  account: string;
  writable: boolean;
  trash: ReturnType<typeof useTrash>;
  onRestore: (item: string) => void;
  onDelete: (item: string) => void;
  onEmpty: () => void;
}) {
  const intl = useIntl();
  const format = useFormat();
  if (items.isPending) {
    return <ListSkeleton />;
  }
  if (items.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("files.trash.loadFailed"))}
        error={items.error}
        onRetry={() => void items.refetch()}
      />
    );
  }
  const list = items.data?.items ?? [];
  if (list.length === 0) {
    return (
      <EmptyState
        icon={Trash2}
        title={intl.formatMessage(m("files.trash.empty"))}
        description={intl.formatMessage(m("files.trash.emptyHelp"))}
      />
    );
  }
  return (
    <div className="flex flex-col gap-3" data-account={account}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("files.trash.help"), {
            count: list.length,
            size: format.bytes(items.data?.bytes ?? 0, { binary: true }),
          })}
        </p>
        {writable ? (
          <ConfirmDialog
            trigger={
              <Button variant="outline">
                <Trash2 aria-hidden="true" />
                {intl.formatMessage(m("files.trash.emptyAll"))}
              </Button>
            }
            title={intl.formatMessage(m("files.trash.emptyTitle"))}
            description={intl.formatMessage(m("files.trash.emptyDescription"), {
              count: list.length,
            })}
            confirmLabel={intl.formatMessage(m("files.trash.emptyAll"))}
            onConfirm={onEmpty}
          />
        ) : null}
      </div>
      <Table>
        <TableHeader>
          <TableRow>
            <TableHead>{intl.formatMessage(m("files.trash.where"))}</TableHead>
            <TableHead>{intl.formatMessage(m("files.trash.when"))}</TableHead>
            <TableHead>{intl.formatMessage(m("files.trash.who"))}</TableHead>
            <TableHead>
              <span className="sr-only">{intl.formatMessage(m("files.browser.actions"))}</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {list.map((item) => (
            <TableRow key={item.id}>
              <TableCell className="break-all">{item.path}</TableCell>
              <TableCell>
                <time dateTime={item.deletedAt} title={format.dateTime(new Date(item.deletedAt))}>
                  {format.relative(new Date(item.deletedAt))}
                </time>
              </TableCell>
              <TableCell>{item.deletedBy ?? ""}</TableCell>
              <TableCell className="text-end">
                {writable ? (
                  <div className="flex justify-end gap-2">
                    <Button size="sm" variant="outline" onClick={() => onRestore(item.id)}>
                      <RotateCcw aria-hidden="true" />
                      {intl.formatMessage(m("files.trash.restore"))}
                    </Button>
                    <ConfirmDialog
                      trigger={
                        <Button size="sm" variant="ghost">
                          {intl.formatMessage(m("files.trash.deleteForGood"))}
                        </Button>
                      }
                      title={intl.formatMessage(m("files.trash.deleteTitle"), {
                        name: baseName(item.path),
                      })}
                      description={intl.formatMessage(m("files.trash.deleteDescription"))}
                      confirmLabel={intl.formatMessage(m("files.trash.deleteForGood"))}
                      onConfirm={() => onDelete(item.id)}
                    />
                  </div>
                ) : null}
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </div>
  );
}

/** What a search found. */
function SearchResults({
  found,
  onOpen,
  onRetry,
}: {
  found: ReturnType<typeof useFileSearch>;
  onOpen: (entry: Entry) => void;
  onRetry: () => void;
}) {
  const intl = useIntl();
  if (found.isPending) {
    return <ListSkeleton rows={3} />;
  }
  if (found.isError) {
    return (
      <ErrorState
        title={intl.formatMessage(m("files.search.failed"))}
        error={found.error}
        onRetry={onRetry}
      />
    );
  }
  const matches = found.data?.matches ?? [];
  if (matches.length === 0) {
    return (
      <EmptyState
        icon={Search}
        title={intl.formatMessage(m("files.search.none"))}
        description={intl.formatMessage(m("files.search.noneHelp"))}
      />
    );
  }
  return (
    <div className="flex flex-col gap-2">
      <p className="text-muted-foreground text-sm">
        {intl.formatMessage(
          found.data?.truncated ? m("files.search.someOf") : m("files.search.count"),
          {
            count: matches.length,
          },
        )}
      </p>
      <ul className="flex flex-col divide-y divide-border rounded-md border border-border">
        {matches.map((match) => (
          <li key={match.path} className="flex flex-col gap-1 px-3 py-2">
            <button
              type="button"
              className="flex items-center gap-2 text-start hover:underline"
              onClick={() => onOpen(match)}
            >
              <EntryIcon entry={match} />
              <span className="break-all">{match.path}</span>
            </button>
            {(match.lines ?? []).map((line) => (
              <p key={line.line} className="ms-6 break-all font-mono text-muted-foreground text-xs">
                {intl.formatMessage(m("files.search.line"), { line: line.line, text: line.text })}
              </p>
            ))}
          </li>
        ))}
      </ul>
    </div>
  );
}

/** The dialogs that ask for a name, a folder, permissions or an archive's name. */
function Ask({
  asking,
  path,
  onClose,
  onFolder,
  onFile,
  onRename,
  onMove,
  onCopy,
  onPermissions,
  onCompress,
  onExtract,
  onDelete,
}: {
  asking: Asking | null;
  path: string;
  onClose: () => void;
  onFolder: (name: string) => Promise<void>;
  onFile: (name: string) => Promise<void>;
  onRename: (entry: Entry, name: string) => Promise<void>;
  onMove: (entries: Entry[], to: string) => Promise<void>;
  onCopy: (entries: Entry[], to: string) => Promise<void>;
  onPermissions: (entries: Entry[], mode: number, recursive: boolean) => Promise<void>;
  onCompress: (entries: Entry[], name: string, format: "zip" | "tar.gz") => Promise<void>;
  onExtract: (entry: Entry, dest: string) => Promise<void>;
  onDelete: (entries: Entry[]) => Promise<void>;
}) {
  const intl = useIntl();
  const formId = useId();
  const [value, setValue] = useState("");
  const [recursive, setRecursive] = useState(false);
  const [format, setFormat] = useState<"zip" | "tar.gz">("zip");
  const [busy, setBusy] = useState(false);
  const [shownFor, setShownFor] = useState<Asking | null>(null);
  if (asking !== shownFor) {
    setShownFor(asking);
    setRecursive(false);
    setFormat("zip");
    setValue(
      !asking
        ? ""
        : asking.what === "rename"
          ? asking.entry.name
          : asking.what === "move" || asking.what === "copy"
            ? path
            : asking.what === "permissions"
              ? octal(asking.entries[0]?.mode ?? 0o644)
              : asking.what === "compress"
                ? `${asking.entries.length === 1 ? (asking.entries[0]?.name ?? "files") : baseName(path) || "files"}.zip`
                : asking.what === "extract"
                  ? join(
                      parentOf(asking.entry.path),
                      asking.entry.name.replace(/\.(zip|tar|tar\.gz|tgz|tar\.zst|tzst)$/i, ""),
                    )
                  : "",
    );
  }
  if (!asking) {
    return null;
  }
  if (asking.what === "delete") {
    return (
      <ConfirmDialog
        open
        onOpenChange={(open) => !open && onClose()}
        destructive={false}
        title={intl.formatMessage(m("files.ask.deleteTitle"), {
          count: asking.entries.length,
          name: asking.entries[0]?.name ?? "",
        })}
        description={intl.formatMessage(m("files.ask.deleteDescription"))}
        confirmLabel={intl.formatMessage(m("files.action.delete"))}
        onConfirm={async () => {
          await onDelete(asking.entries);
          onClose();
        }}
      />
    );
  }
  const titles = {
    folder: m("files.ask.folderTitle"),
    file: m("files.ask.fileTitle"),
    rename: m("files.ask.renameTitle"),
    move: m("files.ask.moveTitle"),
    copy: m("files.ask.copyTitle"),
    permissions: m("files.ask.permissionsTitle"),
    compress: m("files.ask.compressTitle"),
    extract: m("files.ask.extractTitle"),
  };
  const labels = {
    folder: m("files.ask.name"),
    file: m("files.ask.name"),
    rename: m("files.ask.newName"),
    move: m("files.ask.destination"),
    copy: m("files.ask.destination"),
    permissions: m("files.ask.mode"),
    compress: m("files.ask.archiveName"),
    extract: m("files.ask.extractTo"),
  };
  const modeValid = /^[0-7]{3}$/.test(value);
  const valid =
    asking.what === "permissions"
      ? modeValid
      : value.trim() !== "" || asking.what === "move" || asking.what === "copy";
  const submit = async (e: FormEvent) => {
    e.preventDefault();
    if (!valid || busy) {
      return;
    }
    setBusy(true);
    const v = value.trim().replace(/^\/+|\/+$/g, "");
    try {
      switch (asking.what) {
        case "folder":
          await onFolder(v);
          break;
        case "file":
          await onFile(v);
          break;
        case "rename":
          await onRename(asking.entry, v);
          break;
        case "move":
          await onMove(asking.entries, v);
          break;
        case "copy":
          await onCopy(asking.entries, v);
          break;
        case "permissions":
          await onPermissions(asking.entries, Number.parseInt(value, 8), recursive);
          break;
        case "compress":
          await onCompress(asking.entries, v, format);
          break;
        case "extract":
          await onExtract(asking.entry, v);
          break;
      }
      onClose();
    } finally {
      setBusy(false);
    }
  };
  return (
    <Dialog open onOpenChange={(open) => !open && onClose()}>
      <DialogContent>
        <DialogHeader>
          <DialogTitle>{intl.formatMessage(titles[asking.what])}</DialogTitle>
          {asking.what === "move" || asking.what === "copy" ? (
            <DialogDescription>
              {intl.formatMessage(m("files.ask.destinationHelp"), { count: asking.entries.length })}
            </DialogDescription>
          ) : asking.what === "permissions" ? (
            <DialogDescription>{intl.formatMessage(m("files.ask.modeHelp"))}</DialogDescription>
          ) : null}
        </DialogHeader>
        <form id={formId} className="flex flex-col gap-4" onSubmit={(e) => void submit(e)}>
          <Field
            label={intl.formatMessage(labels[asking.what])}
            {...(asking.what === "permissions" && !modeValid
              ? { error: intl.formatMessage(m("files.ask.modeInvalid")) }
              : {})}
            {...(asking.what === "permissions" && modeValid
              ? {
                  description: (
                    <span className="font-mono" translate="no">
                      {symbolic(Number.parseInt(value, 8))}
                    </span>
                  ),
                }
              : {})}
          >
            {(control) => (
              <Input
                {...control}
                autoFocus
                value={value}
                inputMode={asking.what === "permissions" ? "numeric" : undefined}
                onChange={(e) => setValue(e.target.value)}
              />
            )}
          </Field>
          {asking.what === "permissions" && asking.entries.some((x) => x.type === "folder") ? (
            <div className="flex items-center gap-2">
              <Checkbox
                id={`${formId}-recursive`}
                checked={recursive}
                onCheckedChange={(on) => setRecursive(on === true)}
              />
              <Label htmlFor={`${formId}-recursive`}>
                {intl.formatMessage(m("files.ask.recursive"))}
              </Label>
            </div>
          ) : null}
          {asking.what === "compress" ? (
            <Select
              value={format}
              onValueChange={(v) => {
                const next = v === "tar.gz" ? "tar.gz" : "zip";
                setFormat(next);
                setValue(
                  (now) =>
                    now.replace(/\.(zip|tar\.gz)$/i, "") + (next === "zip" ? ".zip" : ".tar.gz"),
                );
              }}
            >
              <SelectTrigger aria-label={intl.formatMessage(m("files.ask.format"))}>
                <SelectValue />
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="zip">{intl.formatMessage(m("files.ask.zip"))}</SelectItem>
                <SelectItem value="tar.gz">{intl.formatMessage(m("files.ask.targz"))}</SelectItem>
              </SelectContent>
            </Select>
          ) : null}
        </form>
        <DialogFooter>
          <Button variant="ghost" onClick={onClose}>
            {intl.formatMessage(m("files.ask.cancel"))}
          </Button>
          <Button type="submit" form={formId} disabled={!valid || busy}>
            {intl.formatMessage(m("files.ask.confirm"))}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}

/** /files: the file manager. */
function Files() {
  const intl = useIntl();
  const choice = useAccountChoice();
  usePageTitle(choice.account ? intl.formatMessage(m("files.browser.title")) : undefined);
  return (
    <FilesPage
      wide
      title={intl.formatMessage(m("files.browser.title"))}
      description={intl.formatMessage(m("files.browser.description"))}
      actions={
        choice.account ? (
          <AccountSelect
            accounts={choice.accounts}
            value={choice.account.id}
            onChange={choice.choose}
          />
        ) : undefined
      }
    >
      {choice.isPending ? (
        <ListSkeleton />
      ) : choice.isError ? (
        <ErrorState
          title={intl.formatMessage(m("files.account.loadFailed"))}
          error={choice.error}
          onRetry={choice.refetch}
        />
      ) : !choice.account ? (
        <EmptyState
          icon={FolderOpen}
          title={intl.formatMessage(m("files.account.none"))}
          description={intl.formatMessage(m("files.account.noneHelp"))}
        />
      ) : (
        <FileBrowser
          key={choice.account.id}
          account={{ id: choice.account.id, slug: choice.account.spec.slug }}
        />
      )}
    </FilesPage>
  );
}

export default function BrowserScreen() {
  return (
    <FilesScreen>
      <Files />
    </FilesScreen>
  );
}
