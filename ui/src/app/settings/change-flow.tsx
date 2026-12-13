import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useIntl } from "react-intl";
import { ChangePreview } from "@/design/components/change-preview";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from "@/design/components/ui/dialog";
import { toast } from "@/design/components/ui/toaster";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import { errorMessage } from "@/lib/errors";
import { applyPreview } from "../screens/changes/api";
import { settingsChangeMessages as m } from "../screens/messages";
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
}

/**
 * Where a preview got to: shown and waiting for the person, finding
 * nothing to change, or failed, which a toast has said.
 */
export type PreviewOutcome = "shown" | "unchanged" | "failed";

/**
 * Runs a change the way every change runs: a preview first, applied only
 * when the person agrees. A preview is applied as it was shown, or sent
 * again when the request asks for that. onApplied gets the change set the
 * panel took, whose job may still be running, or undefined for a request
 * sent again, whose answer is the request's own.
 */
export function useChangeFlow({
  onApplied,
}: {
  onApplied?: (applied: ChangeSet | undefined) => void;
} = {}) {
  const api = useApi();
  const intl = useIntl();
  const queryClient = useQueryClient();
  const [pending, setPending] = useState<Pending | null>(null);
  const [busy, setBusy] = useState(false);

  const preview = async (
    request: ChangeRequest,
    options: PreviewOptions = {},
  ): Promise<PreviewOutcome> => {
    setBusy(true);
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
      toast.error(errorMessage(intl, error));
      return "failed";
    } finally {
      setBusy(false);
    }
  };

  const apply = async () => {
    if (!pending) {
      return;
    }
    setBusy(true);
    try {
      let applied: ChangeSet | undefined;
      if (pending.resend) {
        await pending.request(false);
      } else {
        applied = await applyPreview(api, pending.preview.id);
      }
      toast.success(intl.formatMessage(m.changeApplied, { title: pending.preview.title }));
      setPending(null);
      await queryClient.invalidateQueries();
      onApplied?.(applied);
    } catch (error) {
      toast.error(errorMessage(intl, error));
    } finally {
      setBusy(false);
    }
  };

  return { pending, busy, preview, apply, cancel: () => setPending(null) };
}

export type ChangeFlow = ReturnType<typeof useChangeFlow>;

/**
 * Shows a change's preview in a dialog, with its apply and cancel buttons,
 * naming kinds, actions and resources in the person's language.
 */
export function ChangeDialog({ flow }: { flow: ChangeFlow }) {
  const intl = useIntl();
  const labels = useKindLabels();
  const cs = flow.pending?.preview;
  const confirmText = flow.pending?.confirmText;
  return (
    <Dialog open={cs !== undefined} onOpenChange={(open) => (open ? undefined : flow.cancel())}>
      <DialogContent className="max-h-[90vh] max-w-2xl overflow-y-auto">
        <DialogTitle className="sr-only">{intl.formatMessage(m.changePreviewTitle)}</DialogTitle>
        <DialogDescription className="sr-only">
          {intl.formatMessage(m.changePreviewDescription)}
        </DialogDescription>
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
      </DialogContent>
    </Dialog>
  );
}
