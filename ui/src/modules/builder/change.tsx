import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { useIntl } from "react-intl";
import { useChangeTracker } from "@/app/changes/tracker";
import { needsStepUp, useStepUp } from "@/app/identity/step-up";
import { useKindLabels } from "@/app/screens/resources/labels";
import { ChangePreview } from "@/design/components/change-preview";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from "@/design/components/ui/dialog";
import { toast } from "@/design/components/ui/toaster";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import { errorMessage } from "@/lib/errors";
import { builderKey, type ChangeRequest } from "./api";
import { m } from "./messages";

interface Pending {
  preview: ChangeSet;
  request: ChangeRequest;
  confirmText?: string;
}

/**
 * Runs a change the way every change runs: its preview first, which says
 * what it downloads, builds and switches, and applied only when the person
 * agrees, as the preview showed it. The change tracker follows it after.
 */
export function useChange({ onApplied }: { onApplied?: (applied: ChangeSet) => void } = {}) {
  const api = useApi();
  const intl = useIntl();
  const queryClient = useQueryClient();
  const tracker = useChangeTracker();
  const { guard } = useStepUp();
  const [pending, setPending] = useState<Pending | null>(null);
  const [busy, setBusy] = useState(false);

  /** Previews a change; what kept it from planning, such as fields that aren't valid, is returned. */
  const preview = async (request: ChangeRequest, confirmText?: string): Promise<unknown> => {
    setBusy(true);
    try {
      const cs = await request(true);
      setPending({ preview: cs, request, ...(confirmText ? { confirmText } : {}) });
      return undefined;
    } catch (error) {
      toast.error(errorMessage(intl, error));
      return error;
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
      const applied = await guard(() =>
        unwrap(
          api.POST("/api/v1/changesets/{id}/apply", {
            params: { path: { id: pending.preview.id } },
          }),
        ),
      );
      tracker.track(applied as ChangeSet);
      setPending(null);
      await queryClient.invalidateQueries({ queryKey: builderKey });
      onApplied?.(applied as ChangeSet);
    } catch (error) {
      // Who chose not to confirm it's them still has the preview.
      if (!needsStepUp(error)) {
        toast.error(errorMessage(intl, error));
      }
    } finally {
      setBusy(false);
    }
  };

  return { pending, busy, preview, apply, cancel: () => setPending(null) };
}

export type Change = ReturnType<typeof useChange>;

/** Shows a change's preview, with its apply and cancel buttons. */
export function ChangeDialog({ change }: { change: Change }) {
  const intl = useIntl();
  const labels = useKindLabels();
  const cs = change.pending?.preview;
  return (
    <Dialog open={cs !== undefined} onOpenChange={(open) => (open ? undefined : change.cancel())}>
      <DialogContent className="max-h-[90vh] max-w-2xl overflow-y-auto">
        <DialogTitle className="sr-only">
          {intl.formatMessage(m("builder.change.title"))}
        </DialogTitle>
        <DialogDescription className="sr-only">
          {intl.formatMessage(m("builder.change.description"))}
        </DialogDescription>
        {cs ? (
          <ChangePreview
            changeSet={cs}
            kindLabel={labels.kind}
            actionLabel={labels.action}
            resourceName={labels.resourceName}
            resourceLabel={labels.resourceLabel}
            sourceLabel={labels.source}
            applying={change.busy}
            onApply={change.apply}
            onCancel={change.cancel}
            {...(change.pending?.confirmText ? { confirmText: change.pending.confirmText } : {})}
          />
        ) : null}
      </DialogContent>
    </Dialog>
  );
}
