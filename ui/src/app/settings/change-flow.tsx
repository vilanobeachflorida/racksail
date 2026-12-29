import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useId, useRef, useState } from "react";
import { useIntl } from "react-intl";
import { ChangePreview } from "@/design/components/change-preview";
import { Button } from "@/design/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from "@/design/components/ui/dialog";
import { Alert } from "@/design/components/ui/display";
import { ErrorState } from "@/design/components/ui/states";
import { toast } from "@/design/components/ui/toaster";
import { designMessages } from "@/design/messages";
import { ApiError } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import { needsStepUp, useStepUp } from "../identity/step-up";
import { applyPreview, getChangeSet } from "../screens/changes/api";
import { changeMessages, settingsChangeMessages as m } from "../screens/messages";
import { useKindLabels } from "../screens/resources/labels";

/**
 * Sends a change, as a preview when dryRun is true. A preview that finds
 * nothing to change answers null, and nothing is shown.
 */
export type ChangeRequest = (dryRun: boolean) => Promise<unknown>;

interface Pending {
  preview: ChangeSet;
  request: ChangeRequest;
  /** Applying sends the request again rather than the preview's ID. */
  resend: boolean;
  confirmText?: string;
  /** Whether it took the place of a preview that went out of date before it was applied. */
  stale?: boolean;
}

/** What kept a change from being previewed or applied. */
export interface ChangeFailure {
  error: unknown;
  /** Whether applying the preview failed, rather than making it. */
  applying: boolean;
}

export interface PreviewOptions {
  /**
   * Apply by sending the request again: for changes that carry secret
   * values, which the panel doesn't keep for a preview, and for requests
   * the panel authorizes as they are sent, such as a person's own
   * notification preferences.
   */
  resend?: boolean;
  /**
   * What the person types before a critical change applies, when the
   * name of the resource it changes isn't what they'd know it by.
   */
  confirmText?: string;
  /**
   * Shows what kept the preview from being made where it belongs on the
   * page, such as the panel's reason under the field it's about, and says
   * whether that says all of it. The flow's dialog says whatever it doesn't.
   */
  showProblem?: (error: unknown) => boolean;
}

/**
 * Where a preview got to: shown and waiting for the person, finding
 * nothing to change, or failed, which the page or the flow's dialog says.
 */
export type PreviewOutcome = "shown" | "unchanged" | "failed";

/**
 * Runs a change the way every change runs: a preview first, applied only
 * when the person agrees. A preview is applied as it was shown, or sent
 * again when the request asks for that; when the change would do something
 * else by then, its new preview takes the place of the old one. onApplied gets the change set the
 * panel took, whose job may still be running, or undefined for a request
 * sent again, whose answer is the request's own. What goes wrong stays in
 * the flow's dialog until the person closes it, rather than in a toast
 * that goes by itself.
 */
export function useChangeFlow({
  onApplied,
  restarts = false,
}: {
  onApplied?: (applied: ChangeSet | undefined) => void;
  /**
   * Whether the server or its panel restarts for the change. The page then
   * doesn't read its data again, which may not be answered any more, before
   * it calls onApplied.
   */
  restarts?: boolean;
} = {}) {
  const api = useApi();
  const intl = useIntl();
  const queryClient = useQueryClient();
  const { guard } = useStepUp();
  const [pending, setPending] = useState<Pending | null>(null);
  const [failure, setFailure] = useState<ChangeFailure | null>(null);
  const [busy, setBusy] = useState(false);
  // What had focus when the change was asked for, such as the button that
  // asked: the dialog gives focus back to it as it closes.
  const opener = useRef<HTMLElement | null>(null);

  const preview = async (
    request: ChangeRequest,
    options: PreviewOptions = {},
  ): Promise<PreviewOutcome> => {
    const active = document.activeElement;
    opener.current = active instanceof HTMLElement && active !== document.body ? active : null;
    setBusy(true);
    setFailure(null);
    try {
      const cs = (await request(true)) as ChangeSet | null;
      if (cs === null) {
        return "unchanged";
      }
      setPending({
        preview: cs,
        request,
        resend: options.resend ?? false,
        ...(options.confirmText ? { confirmText: options.confirmText } : {}),
      });
      return "shown";
    } catch (error) {
      if (!options.showProblem?.(error)) {
        setFailure({ error, applying: false });
      }
      return "failed";
    } finally {
      setBusy(false);
    }
  };

  /** The preview the panel made anew, for a change that would do something else by now. */
  const renewed = async (error: unknown): Promise<ChangeSet | null> => {
    const fresh =
      error instanceof ApiError && error.code === "changeset.preview_stale"
        ? error.problem.params?.preview
        : undefined;
    // Without it, the refusal itself says what happened.
    return typeof fresh === "string" ? getChangeSet(api, fresh).catch(() => null) : null;
  };

  const apply = async () => {
    if (!pending) {
      return;
    }
    setBusy(true);
    try {
      let applied: ChangeSet | undefined;
      if (pending.resend) {
        await guard(() => pending.request(false));
      } else {
        applied = await guard(() => applyPreview(api, pending.preview.id));
      }
      toast.success(intl.formatMessage(m.changeApplied, { title: pending.preview.title }));
      setPending(null);
      if (!restarts) {
        await queryClient.invalidateQueries();
      }
      onApplied?.(applied);
    } catch (error) {
      // Who chose not to confirm it's them still has the preview.
      if (!needsStepUp(error)) {
        const preview = await renewed(error);
        if (preview) {
          setPending({ ...pending, preview, stale: true });
        } else {
          setFailure({ error, applying: true });
        }
      }
    } finally {
      setBusy(false);
    }
  };

  const cancel = () => {
    setPending(null);
    setFailure(null);
  };

  return { pending, failure, busy, opener, preview, apply, cancel };
}

export type ChangeFlow = ReturnType<typeof useChangeFlow>;

/**
 * Shows a change's preview in a dialog, with its apply and cancel buttons,
 * naming kinds, actions and resources in the person's language, or what
 * kept it from being previewed or applied.
 */
export function ChangeDialog({ flow }: { flow: ChangeFlow }) {
  const intl = useIntl();
  const labels = useKindLabels();
  const cs = flow.pending?.preview;
  const confirmText = flow.pending?.confirmText;
  const failure = flow.failure;
  // The dialog has no trigger of its own for focus to go back to, so it
  // goes back to what asked for the change, once that's no longer busy,
  // if it's still on the page.
  const [closed, setClosed] = useState(false);
  const { busy, opener } = flow;
  const failureId = useId();
  useEffect(() => {
    if (closed && !busy) {
      setClosed(false);
      if (opener.current?.isConnected) {
        opener.current.focus();
      }
    }
  }, [closed, busy, opener]);
  return (
    <Dialog
      open={cs !== undefined || failure !== null}
      onOpenChange={(open) => (open ? undefined : flow.cancel())}
    >
      <DialogContent
        className="max-h-[90vh] max-w-2xl overflow-y-auto"
        {...(failure ? { "aria-describedby": failureId } : {})}
        onCloseAutoFocus={(event) => {
          event.preventDefault();
          setClosed(true);
        }}
      >
        {failure ? (
          // As the screens' changes dialog says it.
          <>
            <DialogHeader>
              <DialogTitle>
                {failure.applying && cs ? cs.title : intl.formatMessage(m.changePreviewTitle)}
              </DialogTitle>
            </DialogHeader>
            <ErrorState
              id={failureId}
              title={intl.formatMessage(
                failure.applying ? changeMessages.applyFailed : changeMessages.previewFailed,
              )}
              error={failure.error}
            />
            <DialogFooter>
              <Button onClick={flow.cancel}>{intl.formatMessage(designMessages.close)}</Button>
            </DialogFooter>
          </>
        ) : (
          <>
            <DialogTitle className="sr-only">
              {intl.formatMessage(m.changePreviewTitle)}
            </DialogTitle>
            <DialogDescription className="sr-only">
              {intl.formatMessage(m.changePreviewDescription)}
            </DialogDescription>
            {flow.pending?.stale ? (
              <Alert tone="warning">{intl.formatMessage(changeMessages.stale)}</Alert>
            ) : null}
            {cs ? (
              <ChangePreview
                changeSet={cs}
                kindLabel={labels.kind}
                actionLabel={labels.action}
                resourceName={labels.resourceName}
                resourceLabel={labels.resourceLabel}
                sourceLabel={labels.source}
                {...(confirmText ? { confirmText } : {})}
                applying={flow.busy}
                onApply={flow.apply}
                onCancel={flow.cancel}
              />
            ) : null}
          </>
        )}
      </DialogContent>
    </Dialog>
  );
}
