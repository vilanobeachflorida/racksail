import { useCallback, useRef, useState } from "react";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { useChangeFlow } from "@/app/screens/changes/flow";
import { type ChangeOptions, runAction, updateResource } from "@/app/screens/resources/api";
import type { Kind, Resource } from "@/app/screens/resources/kinds";
import { useKindLabels } from "@/app/screens/resources/labels";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";

/** What the dialog says about a change these screens make. */
export interface ChangeWhat {
  title: string;
  description?: string;
  /** What has to be typed first, for what can't be taken back. */
  confirmText?: string;
  /** Called once the change is applied, with its change set. */
  onApplied?: (applied: ChangeSet) => void;
  /**
   * Called when the change can't even be previewed, with why; the dialog
   * says it otherwise.
   */
  onRefused?: (error: unknown) => boolean;
}

/**
 * Previews a change these screens build themselves, such as a machine's
 * new devices, a new machine with its template, or an action whose input
 * they already know, and applies it as every change is applied.
 */
export function useChange() {
  const api = useApi();
  const labels = useKindLabels();
  const applied = useRef<((cs: ChangeSet) => void) | undefined>(undefined);
  const flow = useChangeFlow({ onApplied: (cs) => applied.current?.(cs) });
  const [current, setCurrent] = useState<ChangeWhat | null>(null);
  const [open, setOpen] = useState(false);
  const { preview, reset } = flow;

  const start = useCallback(
    (what: ChangeWhat, send: (options: ChangeOptions) => Promise<ChangeSet>) => {
      applied.current = what.onApplied;
      setCurrent(what);
      setOpen(true);
      preview({ send }).catch((error: unknown) => {
        // The screen may show what kept the change from planning itself;
        // the dialog says it otherwise.
        if (what.onRefused?.(error)) {
          setOpen(false);
          setCurrent(null);
          reset();
        }
      });
    },
    [preview, reset],
  );

  /** Runs an action with input the screen already has. */
  const action = useCallback(
    (what: ChangeWhat, kind: Kind, resource: Resource, name: string, input?: unknown) =>
      start(what, (options) => runAction(api, kind, resource.id, name, input, options)),
    [api, start],
  );

  /** Gives a resource new settings, against the revision they were read at. */
  const update = useCallback(
    (what: ChangeWhat, kind: Kind, resource: Resource, spec: unknown) =>
      start(what, (options) =>
        updateResource(
          api,
          kind,
          resource.id,
          {
            spec,
            ...(resource.labels ? { labels: resource.labels } : {}),
            revision: resource.revision,
          },
          options,
        ),
      ),
    [api, start],
  );

  const dialog = current ? (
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
      {...(current.confirmText ? { confirmText: current.confirmText } : {})}
      flow={flow}
      kindLabel={labels.kind}
      resourceName={labels.resourceName}
    />
  ) : null;
  return { start, action, update, dialog, busy: flow.state.step === "previewing" };
}

export type Change = ReturnType<typeof useChange>;
