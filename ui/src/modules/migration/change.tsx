import { useCallback, useRef, useState } from "react";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { useChangeFlow } from "@/app/screens/changes/flow";
import { type ChangeOptions, runAction, updateResource } from "@/app/screens/resources/api";
import type { Kind, Resource } from "@/app/screens/resources/kinds";
import { useKindLabels } from "@/app/screens/resources/labels";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";

/** What the dialog says about a change the migration screens make. */
export interface ChangeWhat {
  title: string;
  description?: string;
  /** What has to be typed first, for what can't be taken back. */
  confirmText?: string;
  /** Whether the change carries secret values, which previews don't keep. */
  secrets?: boolean;
  /** Called once the change is applied, with its change set. */
  onApplied?: (applied: ChangeSet) => void;
}

/**
 * Previews a change the migration screens build themselves, such as an
 * action, new settings or an import, and applies it as every change is
 * applied, after its preview.
 */
export function useChange() {
  const api = useApi();
  const labels = useKindLabels();
  const applied = useRef<((cs: ChangeSet) => void) | undefined>(undefined);
  const flow = useChangeFlow({ onApplied: (cs) => applied.current?.(cs) });
  const [current, setCurrent] = useState<ChangeWhat | null>(null);
  const [open, setOpen] = useState(false);
  const { preview } = flow;

  const start = useCallback(
    (what: ChangeWhat, send: (options: ChangeOptions) => Promise<ChangeSet>) => {
      applied.current = what.onApplied;
      setCurrent(what);
      setOpen(true);
      // The dialog says what kept the change from planning.
      preview({ send, ...(what.secrets ? { carriesSecrets: true } : {}) }).catch(() => undefined);
    },
    [preview],
  );

  /** Runs one of a migration's actions. */
  const action = useCallback(
    (what: ChangeWhat, kind: Kind, resource: Resource, name: string, input?: unknown) =>
      start(what, (options) => runAction(api, kind, resource.id, name, input, options)),
    [api, start],
  );

  /** Gives a migration new settings, against the revision they were read at. */
  const update = useCallback(
    (
      what: ChangeWhat,
      kind: Kind,
      resource: Resource,
      spec: unknown,
      secrets?: Record<string, string>,
    ) =>
      start({ ...what, ...(secrets ? { secrets: true } : {}) }, (options) =>
        updateResource(
          api,
          kind,
          resource.id,
          {
            spec,
            ...(resource.labels ? { labels: resource.labels } : {}),
            ...(secrets ? { secrets } : {}),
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
