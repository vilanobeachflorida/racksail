import { Check, Copy } from "lucide-react";
import { type ComponentType, type ReactNode, useCallback, useState } from "react";
import { useIntl } from "react-intl";
import { ScreenMessages } from "@/app/screens/catalog";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { type ChangeRequest, useChangeFlow } from "@/app/screens/changes/flow";
import type { Resource } from "@/app/screens/resources/kinds";
import { phaseOf } from "@/app/screens/resources/kinds";
import { useKindLabels } from "@/app/screens/resources/labels";
import { Button } from "@/design/components/ui/button";
import { Badge } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Tooltip } from "@/design/components/ui/overlay";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { type Status, StatusDot } from "@/design/components/ui/states";
import { toast } from "@/design/components/ui/toaster";
import type { ChangeSet } from "@/lib/changes";
import { accountName, asResource, protocolsOf, type Share, type ShareSpec } from "./api";
import { SharesMessages } from "./catalog";
import { m } from "./messages";

export { m };

/** The color each phase of a resource is shown in. */
export const phaseStatus: Record<string, Status> = {
  ready: "ok",
  degraded: "warning",
  failed: "error",
  pending: "pending",
  applying: "pending",
  deleting: "off",
};

/** How a share is doing, in a word and a color. */
export function ShareState({ share, hideLabel }: { share: Share; hideLabel?: boolean }) {
  const intl = useIntl();
  const phase = phaseOf(asResource(share));
  return (
    <StatusDot
      status={phaseStatus[phase] ?? "unknown"}
      label={intl.formatMessage(m("shares.state.phase"), { phase })}
      {...(hideLabel ? { hideLabel } : {})}
    />
  );
}

/** The protocols a share is reached over, as badges. */
export function ProtocolBadges({ spec }: { spec: ShareSpec }) {
  const intl = useIntl();
  return (
    <span className="flex flex-wrap gap-1">
      {protocolsOf(spec).map((p) => (
        <Badge key={p} variant="outline">
          {intl.formatMessage(m("shares.protocol"), { protocol: p })}
        </Badge>
      ))}
    </span>
  );
}

/** Chooses whom something new belongs to: the server, or one of the accounts. */
export function OwnerField({
  value,
  onChange,
  accounts,
  description,
}: {
  /** The account's ID; empty for the server. */
  value: string;
  onChange: (account: string) => void;
  accounts: Resource[];
  description: string;
}) {
  const intl = useIntl();
  return (
    <Field label={intl.formatMessage(m("shares.form.owner"))} description={description}>
      {(control) => (
        <Select value={value || "server"} onValueChange={(v) => onChange(v === "server" ? "" : v)}>
          <SelectTrigger {...control} className="max-w-md">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            <SelectItem value="server">
              {intl.formatMessage(m("shares.form.ownerServer"))}
            </SelectItem>
            {accounts.map((a) => (
              <SelectItem key={a.id} value={a.id}>
                {accountName(a)}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      )}
    </Field>
  );
}

/** A titled part of a screen, with its actions on the right. */
export function Section({
  title,
  description,
  actions,
  children,
}: {
  title: ReactNode;
  description?: ReactNode;
  actions?: ReactNode;
  children: ReactNode;
}) {
  return (
    <section className="flex flex-col gap-3">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="flex min-w-0 flex-col gap-0.5">
          <h2 className="font-semibold text-base">{title}</h2>
          {description ? <p className="text-muted-foreground text-sm">{description}</p> : null}
        </div>
        {actions ? <div className="flex flex-wrap gap-2">{actions}</div> : null}
      </div>
      {children}
    </section>
  );
}

/** A label and its value, in a list of facts. */
export function Fact({ label, children }: { label: ReactNode; children: ReactNode }) {
  return (
    <div className="flex flex-col gap-0.5">
      <dt className="text-muted-foreground text-xs">{label}</dt>
      <dd className="text-sm">{children}</dd>
    </div>
  );
}

/** Copies text, such as a share's address, and says so; the text can still be selected when the browser won't. */
export function CopyButton({ text, label }: { text: string; label: string }) {
  const intl = useIntl();
  const [copied, setCopied] = useState(false);
  const failed = () => toast.error(intl.formatMessage(m("shares.copyFailed")));
  const name = copied ? intl.formatMessage(m("shares.copied")) : label;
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

/** What a change that removes data asks to have typed before it is applied. */
export interface ChangeConfirm {
  confirmText?: string;
}

/**
 * Takes a change the module builds through its preview and applying it,
 * in the panel's change dialog: start opens the dialog on the preview. A
 * change that removes data for good names the text to type first.
 */
export function useChange(options: { onApplied?: (applied: ChangeSet) => void } = {}): {
  start: (
    title: string,
    description: string | undefined,
    request: ChangeRequest,
    confirm?: ChangeConfirm,
  ) => void;
  dialog: ReactNode;
} {
  const labels = useKindLabels();
  const flow = useChangeFlow(options.onApplied ? { onApplied: options.onApplied } : {});
  const [open, setOpen] = useState(false);
  const [what, setWhat] = useState<{
    title: string;
    description?: string;
    confirmText?: string;
  } | null>(null);
  const start = useCallback(
    (
      title: string,
      description: string | undefined,
      request: ChangeRequest,
      confirm: ChangeConfirm = {},
    ) => {
      setWhat({
        title,
        ...(description ? { description } : {}),
        ...(confirm.confirmText ? { confirmText: confirm.confirmText } : {}),
      });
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
      {...(what.confirmText ? { confirmText: what.confirmText } : {})}
      flow={flow}
      kindLabel={labels.kind}
      resourceName={labels.resourceName}
    />
  ) : null;
  return { start, dialog };
}

/** Bytes from a number of gigabytes someone typed; undefined for nothing or nonsense. */
export function gigabytes(text: string): number | undefined {
  const value = Number(text.trim().replace(",", "."));
  if (text.trim() === "" || !Number.isFinite(value) || value <= 0) {
    return undefined;
  }
  return Math.round(value * 1024 ** 3);
}

/** A number of bytes as gigabytes someone can edit. */
export function asGigabytes(bytes: number | undefined): string {
  if (!bytes) {
    return "";
  }
  return String(Math.round((bytes / 1024 ** 3) * 100) / 100);
}

/**
 * A screen with the panel's screen messages beside the module's, for the
 * change previews and forms the module's screens share with the panel's,
 * and with the module's own screens' words.
 */
export function withScreenMessages<P extends object>(Screen: ComponentType<P>): ComponentType<P> {
  return function WithScreenMessages(props: P) {
    return (
      <ScreenMessages>
        <SharesMessages>
          <Screen {...props} />
        </SharesMessages>
      </ScreenMessages>
    );
  };
}
