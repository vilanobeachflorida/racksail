import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Upload as UploadIcon } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { useIntl } from "react-intl";
import type { Kind } from "@/app/screens/resources/kinds";
import { resourcesKey } from "@/app/screens/resources/queries";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Alert, Progress } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Input } from "@/design/components/ui/input";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { useFormat } from "@/lib/format";
import type { Migration } from "../api";
import { m } from "../m";
import {
  archiveTypes,
  forgetArchive,
  getArchiveUpload,
  keptArchive,
  sendArchive,
  type UploadState,
} from "../upload";

const uploadKey = (id: string) => ["migration", "upload", id] as const;

/**
 * The upload of a migration's archive as the server has it now, which
 * the archive panel shows and the scan waits for: read from the agent,
 * it says the archive is all here as soon as it is, whatever the
 * migration's status said when it loaded.
 */
export function useArchiveUpload(id: string, enabled: boolean) {
  const api = useApi();
  return useQuery({
    queryKey: uploadKey(id),
    queryFn: () => getArchiveUpload(api, id),
    refetchOnWindowFocus: false,
    enabled,
  });
}

/**
 * The archive a migration's source is read from, which goes up from the
 * person's computer in pieces: how much of it is here, and the file the
 * rest is sent from. The file chosen on the screen that made the migration
 * goes as soon as the screen knows what is here; after that, choosing the
 * same file again carries on where the upload stopped.
 */
export function ArchivePanel({
  mig,
  kind,
  editable,
}: {
  mig: Migration;
  kind: Kind;
  editable: boolean;
}) {
  const intl = useIntl();
  const api = useApi();
  const f = useFormat();
  const queryClient = useQueryClient();
  const archive = mig.spec.settings.upload;
  const state = useArchiveUpload(mig.id, true);
  const [file, setFile] = useState<File | null>(() => keptArchive(mig.id) ?? null);
  const [progress, setProgress] = useState<{ sent: number; total: number } | null>(null);
  const [error, setError] = useState<unknown>(null);
  const running = useRef<AbortController | null>(null);

  const send = useCallback(
    async (chosen: File, from: UploadState) => {
      running.current?.abort();
      const controller = new AbortController();
      running.current = controller;
      setError(null);
      try {
        const done = await sendArchive(api, mig.id, from, chosen, {
          signal: controller.signal,
          onProgress: (sent, total) => setProgress({ sent, total }),
        });
        forgetArchive(mig.id);
        setFile(null);
        queryClient.setQueryData(uploadKey(mig.id), done);
        // The migration's status says the archive is all here, which the
        // scan waits for.
        void queryClient.invalidateQueries({ queryKey: resourcesKey(kind.name) });
      } catch (e) {
        if (!controller.signal.aborted) {
          setError(e);
          void queryClient.invalidateQueries({ queryKey: uploadKey(mig.id) });
        }
      } finally {
        if (running.current === controller) {
          running.current = null;
          setProgress(null);
        }
      }
    },
    [api, mig.id, kind.name, queryClient],
  );

  const waiting = state.data !== undefined && !state.data.complete;
  useEffect(() => {
    const kept = keptArchive(mig.id);
    const from = queryClient.getQueryData<UploadState>(uploadKey(mig.id));
    if (!kept || !waiting || !editable || !from) {
      return;
    }
    void send(kept, from);
    return () => running.current?.abort();
  }, [mig.id, waiting, editable, send, queryClient]);
  // Leaving the screen stops the upload; the pieces that went stay.
  useEffect(() => () => running.current?.abort(), []);

  if (!archive) {
    return null;
  }
  const sending = progress !== null;
  const sent = progress?.sent ?? state.data?.bytes ?? 0;
  const total = progress?.total ?? state.data?.sizeBytes ?? archive.sizeBytes;
  const wrong = file !== null && file.size !== archive.sizeBytes;
  const size = (bytes: number) => f.bytes(bytes, { binary: true });
  return (
    <Card>
      <CardHeader>
        <CardTitle>{intl.formatMessage(m("migration.upload.title"))}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("migration.upload.description"), {
            name: archive.name,
            size: size(archive.sizeBytes),
          })}
        </p>
        {state.error ? <Alert tone="danger">{errorMessage(intl, state.error)}</Alert> : null}
        {state.data?.complete ? (
          <p className="text-sm">{intl.formatMessage(m("migration.upload.done"))}</p>
        ) : null}
        {waiting || sending ? (
          <div className="flex flex-col gap-1">
            <Progress
              value={total > 0 ? (sent / total) * 100 : 0}
              aria-label={intl.formatMessage(m("migration.upload.sending"), {
                name: archive.name,
              })}
            />
            <p className="text-muted-foreground text-sm" aria-live="polite">
              {intl.formatMessage(m("migration.upload.sent"), {
                sent: size(sent),
                total: size(total),
              })}
            </p>
          </div>
        ) : null}
        {error ? (
          <Alert tone="danger" title={intl.formatMessage(m("migration.upload.failed"))}>
            {errorMessage(intl, error)}
          </Alert>
        ) : null}
        {waiting && editable && !sending ? (
          <div className="flex flex-col gap-3">
            <Field
              label={intl.formatMessage(m("migration.upload.file"))}
              description={intl.formatMessage(m("migration.upload.fileDescription"), {
                name: archive.name,
              })}
              error={
                wrong && file
                  ? intl.formatMessage(m("migration.upload.wrongFile"), {
                      size: size(file.size),
                      want: size(archive.sizeBytes),
                    })
                  : undefined
              }
            >
              <Input
                type="file"
                accept={archiveTypes}
                onChange={(e) => {
                  setFile(e.target.files?.[0] ?? null);
                  setError(null);
                }}
              />
            </Field>
            <div>
              <Button
                variant="outline"
                disabled={!file || wrong}
                onClick={() => {
                  if (file && state.data) {
                    void send(file, state.data);
                  }
                }}
              >
                <UploadIcon aria-hidden="true" />
                {intl.formatMessage(
                  (state.data?.bytes ?? 0) > 0
                    ? m("migration.upload.resume")
                    : m("migration.upload.start"),
                )}
              </Button>
            </div>
          </div>
        ) : null}
      </CardContent>
    </Card>
  );
}
