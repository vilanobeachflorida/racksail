import { useNavigate, useSearch } from "@tanstack/react-router";
import { ArrowLeft, Download, FileDiff, Save } from "lucide-react";
import { lazy, Suspense, useEffect, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { usePageTitle } from "@/app/page-title";
import { CodeEditor, languageForFile } from "@/design/components/code-editor";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import { EmptyState, ErrorState } from "@/design/components/ui/states";
import { toast } from "@/design/components/ui/toaster";
import { ApiError } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { useFormat } from "@/lib/format";
import { cn } from "@/lib/utils";
import { baseName, downloadUrl, parentOf, paths, saveText, useRefreshFiles, useText } from "../api";
import { FilesPage, FilesScreen, ListSkeleton, m, useAccountChoice, useFailure } from "../parts";

// How the file differs from a snapshot loads when the person asks to
// compare, with the snapshot picker's select.
const ComparePanel = lazy(() => import("./compare"));
// What it shows before there's an account loads only then.
const NoAccounts = lazy(() => import("../no-accounts").then((m) => ({ default: m.NoAccounts })));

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
  const text = useText(account, path);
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
        <Suspense fallback={<ListSkeleton rows={4} />}>
          <NoAccounts />
        </Suspense>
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
            <Suspense fallback={<ListSkeleton rows={4} />}>
              <ComparePanel account={account} path={path} />
            </Suspense>
          ) : null}
        </div>
      )}
    </FilesPage>
  );
}

export default function EditorScreen() {
  return (
    <FilesScreen>
      <Editor />
    </FilesScreen>
  );
}
