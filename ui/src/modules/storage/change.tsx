import { useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useCallback, useState } from "react";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { useChangeFlow } from "@/app/screens/changes/flow";
import type { ChangeOptions } from "@/app/screens/resources/api";
import { useKindLabels } from "@/app/screens/resources/labels";
import { resourcesKey } from "@/app/screens/resources/queries";
import type { ChangeSet } from "@/lib/changes";
import { kindNames } from "./data";

/** Sends a change: as a dry run for its preview, or applied. */
export type Sender = (options: ChangeOptions) => Promise<ChangeSet>;

/** Previews a change a form put together, with what has to be typed before it applies. */
export type Previewer = (send: Sender, confirmText?: string) => void;

export interface StorageChange {
  /** What the change is, such as "Add a disk to media". */
  title: string;
  description?: string;
  /** The change to preview at once; without it, the form comes first. */
  send?: Sender;
  /** What is asked before the preview, which previews the change it puts together. */
  form?: (preview: Previewer, busy: boolean) => ReactNode;
  /** What has to be typed before the change applies, such as the serial of the disk it erases. */
  confirmText?: string;
  /** Follows the applied change in the dialog, as for actions that answer when done. */
  keep?: boolean;
  onApplied?: (applied: ChangeSet) => void;
}

/**
 * Runs the module's changes through the panel's preview: what is asked
 * first, what the change does, with whatever it destroys in the protected
 * colors, and applying it, with the name or serial typed first when it
 * destroys data. Once applied, what the screens show loads again.
 */
export function useStorageChange(): { launch: (change: StorageChange) => void; dialog: ReactNode } {
  const labels = useKindLabels();
  const queryClient = useQueryClient();
  const [current, setCurrent] = useState<StorageChange | null>(null);
  const [confirmText, setConfirmText] = useState<string | undefined>(undefined);
  const [open, setOpen] = useState(false);
  const flow = useChangeFlow({
    keep: current?.keep ?? false,
    onApplied: (applied) => {
      for (const kind of Object.values(kindNames)) {
        void queryClient.invalidateQueries({ queryKey: resourcesKey(kind) });
      }
      current?.onApplied?.(applied);
    },
  });

  const launch = useCallback(
    (change: StorageChange) => {
      setCurrent(change);
      setConfirmText(change.confirmText);
      setOpen(true);
      if (change.send) {
        // What kept the change from planning shows in the dialog.
        flow.preview({ send: change.send }).catch(() => {});
      } else {
        flow.reset();
      }
    },
    [flow],
  );

  const preview = useCallback<Previewer>(
    (send, confirm) => {
      setConfirmText(confirm);
      flow.preview({ send }).catch(() => {});
    },
    [flow],
  );

  if (!current) {
    return { launch, dialog: null };
  }
  const dialog = (
    <ChangeDialog
      open={open}
      onOpenChange={(next) => {
        setOpen(next);
        if (!next) {
          setCurrent(null);
        }
      }}
      title={current.title}
      {...(current.description ? { description: current.description } : {})}
      flow={flow}
      kindLabel={labels.kind}
      resourceName={labels.resourceName}
      {...(confirmText ? { confirmText } : {})}
      {...(current.form ? { form: current.form(preview, flow.state.step === "previewing") } : {})}
    />
  );
  return { launch, dialog };
}
