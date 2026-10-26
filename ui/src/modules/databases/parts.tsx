import { Check, Copy } from "lucide-react";
import { type ReactNode, useCallback, useState } from "react";
import { type IntlShape, useIntl } from "react-intl";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { type ChangeRequest, useChangeFlow } from "@/app/screens/changes/flow";
import { useKindLabels } from "@/app/screens/resources/labels";
import { Button } from "@/design/components/ui/button";
import { Tooltip } from "@/design/components/ui/overlay";
import { toast } from "@/design/components/ui/toaster";
import type { ChangeSet } from "@/lib/changes";
import type { EngineInfo } from "./api";
import { m } from "./m";

export { m };

/**
 * An engine's name, such as MariaDB: the catalog's, or the module's own
 * word for it when the catalog isn't loaded, as for who may not see it.
 */
export function engineName(
  intl: IntlShape,
  engines: readonly EngineInfo[],
  engine: string,
): string {
  const title = engines.find((e) => e.id === engine)?.title;
  if (title) {
    return title;
  }
  const id = `databases.kinds.server.values.engine.${engine}`;
  return Object.hasOwn(intl.messages, id) ? intl.formatMessage({ id }) : engine;
}

/** A time in milliseconds, in milliseconds below a second and in seconds above. */
export function formatMs(intl: IntlShape, ms: number): string {
  return ms < 1000
    ? intl.formatNumber(ms, {
        style: "unit",
        unit: "millisecond",
        unitDisplay: "short",
        maximumFractionDigits: 0,
      })
    : intl.formatNumber(ms / 1000, {
        style: "unit",
        unit: "second",
        unitDisplay: "short",
        maximumFractionDigits: ms < 10_000 ? 2 : 1,
      });
}

/** Copies text, such as a statement, and says so; the text can still be selected when the browser won't. */
export function CopyButton({ text, label }: { text: string; label: string }) {
  const intl = useIntl();
  const [copied, setCopied] = useState(false);
  const failed = () => toast.error(intl.formatMessage(m("databases.copyFailed")));
  const name = copied ? intl.formatMessage(m("databases.copied")) : label;
  return (
    <Tooltip content={name}>
      <Button
        variant="ghost"
        size="icon-sm"
        aria-label={name}
        onClick={() => {
          if (!navigator.clipboard) {
            failed();
            return;
          }
          navigator.clipboard.writeText(text).then(() => setCopied(true), failed);
        }}
      >
        {copied ? <Check aria-hidden="true" /> : <Copy aria-hidden="true" />}
      </Button>
    </Tooltip>
  );
}

/**
 * Takes a change the module builds through its preview and applying it,
 * in the panel's change dialog: start opens the dialog on the preview.
 */
export function useChange(options: { onApplied?: (applied: ChangeSet) => void } = {}): {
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
