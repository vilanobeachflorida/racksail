import { type FormEvent, useId, useState } from "react";
import { useIntl } from "react-intl";
import { Button } from "@/design/components/ui/button";
import { RadioGroup, RadioGroupItem } from "@/design/components/ui/choice";
import { ConfirmDialog } from "@/design/components/ui/confirm-dialog";
import { Alert } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import { Skeleton } from "@/design/components/ui/skeleton";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { useFormat } from "@/lib/format";
import { useStepUp } from "../identity/step-up";
import { isOn, useModuleStates } from "../modules";
import { uploadCopy, useStickCopies } from "./api";
import { m } from "./messages";
import { TurnOn } from "./pools";
import type { Restart } from "./waiting";

type From = Schemas["RestoreCopyInput"]["from"];

/**
 * Brings the settings of a server's panel back from an encrypted copy: the
 * newest on the stick, when it is the server's own, or a file someone
 * downloaded. The key is tried before anything is replaced.
 */
export function RestoreCopy({ onRestart }: { onRestart: (restart: Restart) => void }) {
  const on = isOn(useModuleStates(), "backups");
  const copies = useStickCopies(on);
  if (!on) {
    return <TurnOn module="backups" why={m("stick.backupsOff")} label={m("stick.backupsTurnOn")} />;
  }
  if (copies.isPending) {
    return <Skeleton className="h-32 w-full" />;
  }
  // Without the list, as without the stick, a file still does.
  return <RestoreForm newest={copies.data?.[0]?.time} onRestart={onRestart} />;
}

function RestoreForm({
  newest,
  onRestart,
}: {
  newest: string | undefined;
  onRestart: (restart: Restart) => void;
}) {
  const intl = useIntl();
  const f = useFormat();
  const api = useApi();
  const id = useId();
  const { guard } = useStepUp();
  const [from, setFrom] = useState<From>(newest ? "stick" : "upload");
  const [file, setFile] = useState<File | null>(null);
  const [key, setKey] = useState("");
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState<string | null>(null);
  const [confirming, setConfirming] = useState(false);
  const restore = (dryRun: boolean) =>
    guard(() =>
      unwrap(
        api.POST("/api/v1/core/usb-stick/restore", {
          params: { query: { dryRun } },
          body: { from, key: key.trim() },
        }),
      ),
    );
  // Every step says what went wrong in the same place, and nothing has
  // changed until the last one worked.
  const attempt = async (run: () => Promise<void>) => {
    setBusy(true);
    setProblem(null);
    try {
      await run();
    } catch (error) {
      setProblem(errorMessage(intl, error));
      setConfirming(false);
    } finally {
      setBusy(false);
    }
  };
  const check = (e: FormEvent) => {
    e.preventDefault();
    void attempt(async () => {
      if (from === "upload" && file) {
        await uploadCopy(api, file);
      }
      await restore(true);
      setConfirming(true);
    });
  };
  return (
    <>
      <Form className="flex flex-col gap-4" onSubmit={check}>
        {newest ? (
          <RadioGroup
            value={from}
            onValueChange={(v) => setFrom(v as From)}
            aria-label={intl.formatMessage(m("stick.copyFrom"))}
          >
            <div className="flex items-center gap-2">
              <RadioGroupItem id={`${id}-stick`} value="stick" />
              <Label htmlFor={`${id}-stick`}>
                {intl.formatMessage(m("stick.copyOnStick"), { when: f.dateTime(new Date(newest)) })}
              </Label>
            </div>
            <div className="flex items-center gap-2">
              <RadioGroupItem id={`${id}-upload`} value="upload" />
              <Label htmlFor={`${id}-upload`}>{intl.formatMessage(m("stick.copyFile"))}</Label>
            </div>
          </RadioGroup>
        ) : null}
        {from === "upload" ? (
          <Field
            label={intl.formatMessage(m("stick.copyFileLabel"))}
            description={intl.formatMessage(m("stick.copyFileHelp"))}
            check={file === null ? intl.formatMessage(m("stick.copyFileMissing")) : undefined}
          >
            <Input type="file" onChange={(e) => setFile(e.target.files?.[0] ?? null)} />
          </Field>
        ) : null}
        <Field
          label={intl.formatMessage(m("stick.copyKey"))}
          description={intl.formatMessage(m("stick.copyKeyHelp"))}
        >
          <Input
            value={key}
            required
            autoComplete="off"
            spellCheck={false}
            translate="no"
            className="font-mono"
            onChange={(e) => setKey(e.target.value)}
          />
        </Field>
        {problem ? (
          <Alert tone="danger" title={intl.formatMessage(m("stick.copyFailed"))}>
            {problem}
          </Alert>
        ) : null}
        <div>
          <Button type="submit" aria-haspopup="dialog" busy={busy && !confirming}>
            {intl.formatMessage(m("stick.copyRestore"))}
          </Button>
        </div>
      </Form>
      <ConfirmDialog
        open={confirming}
        onOpenChange={setConfirming}
        title={intl.formatMessage(m("stick.copyConfirm"))}
        description={intl.formatMessage(m("stick.copyConfirmHelp"))}
        confirmLabel={intl.formatMessage(m("stick.copyRestore"))}
        busy={busy}
        onConfirm={() =>
          attempt(async () => {
            await restore(false);
            onRestart({ for: "copy" });
          })
        }
      />
    </>
  );
}
