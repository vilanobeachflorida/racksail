import { useQueryClient } from "@tanstack/react-query";
import { useEffect, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { Button } from "@/design/components/ui/button";
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogTitle,
} from "@/design/components/ui/dialog";
import { Alert, Progress } from "@/design/components/ui/display";
import { toast } from "@/design/components/ui/toaster";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import { keepChange, type PendingChange as Pending, probation, undoChange } from "./api";
import { networkKey, usePendingChange } from "./hooks";
import { m } from "./text";

/** The moments of the countdown screen readers hear about. */
const marks = [40, 20, 10, 0];

/** The changes whose countdown someone closed, which stays closed on every screen. */
const closed = new Set<string>();

/** The whole seconds until a moment, counted down each second while there is one. */
export function useSecondsLeft(deadline: string | undefined): number | undefined {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!deadline) {
      return;
    }
    setNow(Date.now());
    const timer = setInterval(() => setNow(Date.now()), 1000);
    return () => clearInterval(timer);
  }, [deadline]);
  if (!deadline) {
    return undefined;
  }
  return Math.max(0, Math.ceil((Date.parse(deadline) - now) / 1000));
}

/**
 * Keeping the change waiting, or going back now, and the buttons that do:
 * none for someone who may not, and none once the time ran out.
 */
function useAnswer(change: Pending | null, left: number | undefined, onAnswered?: () => void) {
  const intl = useIntl();
  const api = useApi();
  const queryClient = useQueryClient();
  const allowed = usePermission();
  const [busy, setBusy] = useState<"keep" | "undo" | null>(null);
  const canAnswer = allowed("network.settings.update");
  const over = left === 0;
  const answer = async (keep: boolean) => {
    if (!change) {
      return;
    }
    setBusy(keep ? "keep" : "undo");
    try {
      const done = keep ? await keepChange(api, change.token) : await undoChange(api, change.token);
      if (!done) {
        toast.error(intl.formatMessage(m("network.pending.gone")));
      } else if (keep) {
        toast.success(intl.formatMessage(m("network.pending.kept")));
      } else {
        toast.success(intl.formatMessage(m("network.pending.undone")));
      }
      closed.add(change.token);
      onAnswered?.();
    } catch (error) {
      toast.error(errorMessage(intl, error));
    } finally {
      setBusy(null);
      await queryClient.invalidateQueries({ queryKey: networkKey });
    }
  };
  const buttons = canAnswer ? (
    <>
      <Button
        variant="outline"
        size="sm"
        busy={busy === "undo"}
        disabled={busy !== null || over}
        onClick={() => void answer(false)}
      >
        {intl.formatMessage(m("network.pending.undo"))}
      </Button>
      <Button
        size="sm"
        busy={busy === "keep"}
        disabled={busy !== null || over}
        onClick={() => void answer(true)}
      >
        {intl.formatMessage(m("network.pending.keep"))}
      </Button>
    </>
  ) : null;
  return { buttons, canAnswer, over };
}

/**
 * A network change waiting to be kept, as a banner: how long is left, and
 * buttons to keep it or go back now. Keeping it from the browser is how the
 * panel knows the server can still be reached; when nobody does in time,
 * the server goes back to the configuration before by itself.
 */
export function PendingChange() {
  const intl = useIntl();
  const pending = usePendingChange();
  const change = pending.data ?? null;
  const left = useSecondsLeft(change?.deadline);
  const { buttons, over } = useAnswer(change, left);
  if (!change || left === undefined) {
    return null;
  }
  return (
    <Alert tone="warning" title={intl.formatMessage(m("network.pending.title"))} actions={buttons}>
      {over
        ? intl.formatMessage(m("network.pending.over"))
        : intl.formatMessage(m("network.pending.left"), { seconds: left })}
    </Alert>
  );
}

/**
 * The countdown of a network change waiting to be kept, in front of the
 * screen, once for each change: closing it leaves the banners of the
 * network screens and the home card.
 */
export function PendingDialog() {
  const intl = useIntl();
  const pending = usePendingChange();
  const change = pending.data ?? null;
  const left = useSecondsLeft(change?.deadline);
  // Bumped when the countdown is closed, which then stays closed.
  const [, setClosings] = useState(0);
  const close = () => setClosings((n) => n + 1);
  const { buttons, canAnswer, over } = useAnswer(change, left, close);
  // What screen readers last heard of the time left: when the countdown
  // opens, then as it passes 40, 20 and 10 seconds, not every second.
  const [announced, setAnnounced] = useState<number | undefined>(undefined);
  useEffect(() => {
    setAnnounced((heard) =>
      left === undefined
        ? undefined
        : heard === undefined || marks.some((mark) => left <= mark && heard > mark)
          ? left
          : heard,
    );
  }, [left]);
  if (!change || left === undefined) {
    return null;
  }
  const seconds = { seconds: left };
  return (
    <Dialog
      open={!closed.has(change.token)}
      onOpenChange={(open) => {
        if (!open) {
          closed.add(change.token);
          close();
        }
      }}
    >
      <DialogContent className="max-w-md">
        <DialogTitle>{intl.formatMessage(m("network.pending.dialog_title"))}</DialogTitle>
        <DialogDescription>
          {intl.formatMessage(m("network.pending.dialog_description"))}
        </DialogDescription>
        <div className="flex flex-col gap-2">
          <p className="font-semibold text-3xl tabular-nums" aria-hidden="true">
            {over
              ? intl.formatMessage(m("network.pending.over_short"))
              : intl.formatMessage(m("network.pending.countdown"), seconds)}
          </p>
          <p className="sr-only" aria-live="polite">
            {over
              ? intl.formatMessage(m("network.pending.over"))
              : intl.formatMessage(m("network.pending.left"), { seconds: announced ?? left })}
          </p>
          <Progress
            value={(left / probation) * 100}
            tone={left > 20 ? "warning" : "danger"}
            aria-label={intl.formatMessage(m("network.pending.left"), seconds)}
          />
          <p className="text-muted-foreground text-sm">
            {intl.formatMessage(m("network.pending.unreachable"))}
          </p>
        </div>
        <DialogFooter>
          {canAnswer ? (
            buttons
          ) : (
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("network.pending.not_allowed"))}
            </p>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  );
}
