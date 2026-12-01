import { useNavigate, useSearch } from "@tanstack/react-router";
import { ArrowLeft, Download, FileDiff, Save } from "lucide-react";
import { useEffect, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { usePageTitle } from "@/app/page-title";
import { CodeEditor, languageForFile } from "@/design/components/code-editor";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { toast } from "@/design/components/ui/toaster";
import { ApiError } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import { cn } from "@/lib/utils";
import {
  baseName,
  type Diff,
  downloadUrl,
  parentOf,
  paths,
  saveText,
  useDiff,
  useRefreshFiles,
  useText,
  useVersions,
} from "../api";
import { FilesPage, FilesScreen, ListSkeleton, m, useAccountChoice, useFailure } from "../parts";

/** /files/edit: a file in the code editor, and how it differs from a snapshot. */
function Editor() {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const allowed = usePermission();
  const failed = useFailure();
  const refresh = useRefreshFiles();
  const format = useFormat();
  const search = useSearch({ strict: false }) as { path?: unknown; compare?: unknown };
  const choice = useAccountChoice();
  const account = choice.account?.id ?? "";
  const path = typeof search.path === "string" ? search.path : "";
  const [comparing, setComparing] = useState(search.compare === true || search.compare === "true");
  const [version, setVersion] = useState("");
  const text = useText(account, path);
  const versions = useVersions(account, path, comparing);
  const diff = useDiff(account, path, version, comparing);
  const [value, setValue] = useState<string | null>(null);
  const [base, setBase] = useState("");
  const [saving, setSaving] = useState(false);
  const [conflict, setConflict] = useState(false);
  usePageTitle(path ? baseName(path) : undefined);

  // What the editor holds starts as the file, and follows it until edited.
  useEffect(() => {
    if (text.data && value === null) {
      setValue(text.data.content);
      setBase(text.data.sha256 ?? "");
    }
  }, [text.data, value]);

  const writable = allowed("files.file.write") && (text.data?.writable ?? false);
  const dirty = value !== null && text.data !== undefined && value !== text.data.content;
  // Saving is against the version opened, or the one a conflict reloaded.
  const save = async (content: string, expect = base) => {
    if (!writable || saving) {
      return;
    }
    setSaving(true);
    try {
      await saveText(api, account, { path, content, expect });
      toast.success(intl.formatMessage(m("files.editor.saved"), { name: baseName(path) }));
      setConflict(false);
      await refresh(account);
      setValue(null);
    } catch (error) {
      if (error instanceof ApiError && error.code === "files.changed") {
        setConflict(true);
      } else {
        failed(error);
      }
    } finally {
      setSaving(false);
    }
  };
  const back = () => void navigate({ to: paths.files, search: { account, path: parentOf(path) } });

  return (
    <FilesPage
      wide
      title={baseName(path) || intl.formatMessage(m("files.editor.title"))}
      description={path}
      actions={
        <>
          <Button variant="ghost" onClick={back}>
            <ArrowLeft aria-hidden="true" />
            {intl.formatMessage(m("files.editor.back"))}
          </Button>
          <Button
            variant={comparing ? "secondary" : "outline"}
            aria-pressed={comparing}
            onClick={() => setComparing((on) => !on)}
          >
            <FileDiff aria-hidden="true" />
            {intl.formatMessage(m("files.editor.compare"))}
          </Button>
          {writable ? (
            <Button onClick={() => value !== null && void save(value)} disabled={!dirty || saving}>
              <Save aria-hidden="true" />
              {intl.formatMessage(m("files.editor.save"))}
            </Button>
          ) : null}
        </>
      }
    >
      {conflict ? (
        <Alert
          tone="warning"
          title={intl.formatMessage(m("files.editor.conflictTitle"))}
          actions={
            <>
              <Button
                size="sm"
                variant="outline"
                disabled={saving}
                onClick={async () => {
                  const fresh = await text.refetch();
                  if (fresh.data && value !== null) {
                    setBase(fresh.data.sha256 ?? "");
                    await save(value, fresh.data.sha256 ?? "");
                  }
                }}
              >
                {intl.formatMessage(m("files.editor.keepMine"))}
              </Button>
              <Button
                size="sm"
                variant="outline"
                disabled={saving}
                onClick={async () => {
                  await text.refetch();
                  // The editor takes the file as it is now.
                  setValue(null);
                  setConflict(false);
                }}
              >
                {intl.formatMessage(m("files.editor.useTheirs"))}
              </Button>
            </>
          }
        >
          {intl.formatMessage(m("files.editor.conflict"))}
        </Alert>
      ) : null}
      {choice.isError ? (
        <ErrorState
          title={intl.formatMessage(m("files.account.loadFailed"))}
          error={choice.error}
          onRetry={choice.refetch}
        />
      ) : !choice.account && !choice.isPending ? (
        <EmptyState
          title={intl.formatMessage(m("files.account.none"))}
          description={intl.formatMessage(m("files.account.noneHelp"))}
        />
      ) : path === "" ? (
        // An address without a file's path, which nothing would load.
        <EmptyState
          title={intl.formatMessage(m("files.editor.noFile"))}
          description={intl.formatMessage(m("files.editor.noFileHelp"))}
        />
      ) : text.isPending ? (
        <ListSkeleton rows={10} />
      ) : text.isError ? (
        <ErrorState
          title={intl.formatMessage(m("files.editor.loadFailed"))}
          error={text.error}
          onRetry={() => void text.refetch()}
        />
      ) : text.data.binary || text.data.tooLarge ? (
        <EmptyState
          icon={Download}
          title={intl.formatMessage(
            text.data.binary ? m("files.editor.binary") : m("files.editor.tooLarge"),
          )}
          description={intl.formatMessage(m("files.editor.downloadHelp"), {
            size: format.bytes(text.data.size, { binary: true }),
          })}
          action={
            <Button asChild>
              <a href={downloadUrl(account, path)} download={baseName(path)}>
                <Download aria-hidden="true" />
                {intl.formatMessage(m("files.action.download"))}
              </a>
            </Button>
          }
        />
      ) : (
        <div className={cn("grid gap-4", comparing ? "xl:grid-cols-2" : "")}>
          <div className="flex min-w-0 flex-col gap-2">
            {!writable ? (
              <p className="text-muted-foreground text-sm">
                {intl.formatMessage(m("files.editor.readOnly"))}
              </p>
            ) : null}
            <CodeEditor
              value={value ?? text.data.content}
              onChange={setValue}
              language={languageForFile(path)}
              readOnly={!writable}
              label={intl.formatMessage(m("files.editor.label"), { name: baseName(path) })}
              height="70vh"
              onSave={(v) => void save(v)}
            />
            <p className="text-muted-foreground text-xs">
              {intl.formatMessage(dirty ? m("files.editor.unsaved") : m("files.editor.savedAt"), {
                when: format.relative(new Date(text.data.modTime)),
              })}
            </p>
          </div>
          {comparing ? (
            <section
              className="flex min-w-0 flex-col gap-3"
              aria-label={intl.formatMessage(m("files.diff.title"))}
            >
              {versions.isPending ? (
                <ListSkeleton rows={4} />
              ) : (versions.data ?? []).length === 0 ? (
                <EmptyState
                  icon={FileDiff}
                  title={intl.formatMessage(m("files.diff.noSnapshots"))}
                  description={intl.formatMessage(m("files.diff.noSnapshotsHelp"))}
                />
              ) : (
                <>
                  <Select
                    value={version || (versions.data?.[0]?.id ?? "")}
                    onValueChange={setVersion}
                  >
                    <SelectTrigger aria-label={intl.formatMessage(m("files.diff.snapshot"))}>
                      <SelectValue />
                    </SelectTrigger>
                    <SelectContent>
                      {(versions.data ?? []).map((v) => (
                        <SelectItem key={v.id} value={v.id}>
                          {intl.formatMessage(m("files.diff.taken"), {
                            when: format.dateTime(new Date(v.taken)),
                            size: format.bytes(v.size, { binary: true }),
                          })}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                  {diff.isPending ? (
                    <ListSkeleton rows={6} />
                  ) : diff.isError ? (
                    <ErrorState
                      title={intl.formatMessage(m("files.diff.failed"))}
                      error={diff.error}
                      onRetry={() => void diff.refetch()}
                    />
                  ) : (
                    <DiffView diff={diff.data} />
                  )}
                </>
              )}
            </section>
          ) : null}
        </div>
      )}
    </FilesPage>
  );
}

/** How a file differs from a snapshot of it, stretch by stretch. */
export function DiffView({ diff }: { diff: Diff }) {
  const intl = useIntl();
  if (diff.same) {
    return <p className="text-sm">{intl.formatMessage(m("files.diff.same"))}</p>;
  }
  if (diff.binary || diff.large) {
    return (
      <p className="text-sm">
        {intl.formatMessage(diff.binary ? m("files.diff.binary") : m("files.diff.large"))}
      </p>
    );
  }
  return (
    <div className="flex flex-col gap-3">
      <p className="text-sm">
        {intl.formatMessage(diff.gone ? m("files.diff.gone") : m("files.diff.summary"), {
          added: diff.added,
          removed: diff.removed,
        })}
      </p>
      {(diff.hunks ?? []).map((hunk) => (
        <figure
          key={`${hunk.oldStart}-${hunk.newStart}`}
          className="overflow-x-auto rounded-md border border-border bg-card font-mono text-xs"
        >
          <figcaption className="border-border border-b bg-muted px-3 py-1 text-muted-foreground">
            {intl.formatMessage(m("files.diff.hunk"), {
              oldStart: hunk.oldStart,
              oldLines: hunk.oldLines,
              newStart: hunk.newStart,
              newLines: hunk.newLines,
            })}
          </figcaption>
          <ol>
            {(hunk.lines ?? []).map((line, i) => (
              <li
                // Lines repeat; their place in the stretch tells them apart.
                // biome-ignore lint/suspicious/noArrayIndexKey: lines of a stretch have no id but their order.
                key={i}
                className={cn(
                  "whitespace-pre px-3",
                  line.kind === "added" && "bg-success-subtle",
                  line.kind === "removed" && "bg-danger-subtle",
                )}
              >
                <span className="me-2 select-none text-muted-foreground" aria-hidden="true">
                  {line.kind === "added" ? "+" : line.kind === "removed" ? "-" : " "}
                </span>
                <span className="sr-only">
                  {intl.formatMessage(
                    line.kind === "added"
                      ? m("files.diff.addedLine")
                      : line.kind === "removed"
                        ? m("files.diff.removedLine")
                        : m("files.diff.sameLine"),
                  )}
                </span>
                {line.text}
              </li>
            ))}
          </ol>
        </figure>
      ))}
    </div>
  );
}

export default function EditorScreen() {
  return (
    <FilesScreen>
      <Editor />
    </FilesScreen>
  );
}
