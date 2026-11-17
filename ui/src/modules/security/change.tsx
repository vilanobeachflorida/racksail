import { type ReactNode, useCallback, useState } from "react";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { type ChangeRequest, useChangeFlow } from "@/app/screens/changes/flow";
import { useKindLabels } from "@/app/screens/resources/labels";
import type { ChangeSet } from "@/lib/changes";

/**
 * Takes a change of the module's resources through the panel's change
 * dialog: start opens it on the change's preview, which changes nothing,
 * and applying it sends the change as previewed.
 */
export function useSecurityChange(options: { onApplied?: (applied: ChangeSet) => void } = {}): {
  start: (title: string, description: string | undefined, request: ChangeRequest) => void;
  dialog: ReactNode;
} {
  const labels = useKindLabels();
  const flow = useChangeFlow(options.onApplied ? { onApplied: options.onApplied } : {});
  const [open, setOpen] = useState(false);
  const [what, setWhat] = useState<{ title: string; description?: string } | null>(null);
  const start = useCallback(
    (title: string, description: string | undefined, request: ChangeRequest) => {
      setWhat(description ? { title, description } : { title });
      setOpen(true);
      // What kept the change from planning shows in the dialog.
      flow.preview(request).catch(() => {});
    },
    [flow],
  );
  const dialog = what ? (
    <ChangeDialog
      open={open}
      onOpenChange={(next) => {
        setOpen(next);
        if (!next) {
          setWhat(null);
        }
      }}
      title={what.title}
      {...(what.description ? { description: what.description } : {})}
      flow={flow}
      kindLabel={labels.kind}
      resourceName={labels.resourceName}
    />
  ) : null;
  return { start, dialog };
}
