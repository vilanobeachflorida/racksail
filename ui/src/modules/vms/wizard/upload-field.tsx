import { Upload as UploadIcon } from "lucide-react";
import { useEffect, useId, useRef, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { Alert, Progress } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Input } from "@/design/components/ui/input";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { useFormat } from "@/lib/format";
import { type Owner, ownerParam } from "../api";
import { m } from "../m";
import { importName, uploadForImport } from "../upload";

/**
 * Uploads a backup or disk image from the person's computer into the
 * owner's imports directory, where machines are made from it, and says
 * where it went.
 */
export function ImportUploadField({
  owner,
  accept,
  onKept,
}: {
  owner: Owner;
  accept?: string;
  onKept: (path: string, file: string) => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const f = useFormat();
  const fileId = useId();
  const [file, setFile] = useState<File | null>(null);
  const [progress, setProgress] = useState<{ sent: number; total: number } | null>(null);
  const [error, setError] = useState<unknown>(null);
  const abort = useRef<AbortController | null>(null);
  useEffect(() => () => abort.current?.abort(), []);
  const nameBad = file !== null && !importName.test(file.name);
  const working = progress !== null && error === null;

  const send = async () => {
    if (!file || nameBad) {
      return;
    }
    const controller = new AbortController();
    abort.current = controller;
    setError(null);
    setProgress({ sent: 0, total: file.size });
    try {
      const path = await uploadForImport(api, ownerParam(owner), file, {
        signal: controller.signal,
        onProgress: (sent, total) => setProgress({ sent, total }),
      });
      setProgress(null);
      setFile(null);
      onKept(path, file.name);
    } catch (e) {
      setError(e);
    }
  };

  return (
    <div className="flex flex-col gap-2 md:col-span-2">
      <Field
        id={fileId}
        label={intl.formatMessage(m("vms.wizard.uploadFile"))}
        description={intl.formatMessage(m("vms.wizard.uploadFileHelp"))}
        error={nameBad ? intl.formatMessage(m("vms.wizard.uploadNameBad")) : undefined}
      >
        <Input
          type="file"
          accept={accept}
          disabled={working}
          onChange={(e) => {
            setFile(e.target.files?.[0] ?? null);
            setError(null);
          }}
        />
      </Field>
      {progress ? (
        <>
          <Progress
            value={progress.total > 0 ? (progress.sent / progress.total) * 100 : 0}
            aria-label={intl.formatMessage(m("vms.isos.sending"), { name: file?.name ?? "" })}
          />
          <p className="text-muted-foreground text-sm" aria-live="polite">
            {intl.formatMessage(m("vms.isos.sent"), {
              sent: f.bytes(progress.sent, { binary: true }),
              total: f.bytes(progress.total, { binary: true }),
            })}
          </p>
        </>
      ) : null}
      {error ? (
        <Alert tone="danger" title={intl.formatMessage(m("vms.isos.uploadFailed"))}>
          {errorMessage(intl, error)}
        </Alert>
      ) : null}
      <div>
        <Button
          variant="outline"
          onClick={() => void send()}
          disabled={!file || nameBad || working}
          busy={working}
        >
          <UploadIcon aria-hidden="true" />
          {intl.formatMessage(error ? m("vms.isos.resume") : m("vms.isos.upload"))}
        </Button>
      </div>
    </div>
  );
}
