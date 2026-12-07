import { Check, CircleAlert, Copy, TriangleAlert } from "lucide-react";
import { type ReactNode, useCallback, useMemo, useState } from "react";
import { useIntl } from "react-intl";
import { useSession } from "@/app/identity/session";
import { usePermission } from "@/app/modules";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { type FlowOptions, useChangeFlow } from "@/app/screens/changes/flow";
import type { ChangeOptions } from "@/app/screens/resources/api";
import { phaseOf } from "@/app/screens/resources/kinds";
import { useKindLabels } from "@/app/screens/resources/labels";
import { isForbidden } from "@/app/screens/resources/queries";
import { PhaseBadge } from "@/app/screens/resources/values";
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
import { ErrorState } from "@/design/components/ui/states";
import { toast } from "@/design/components/ui/toaster";
import type { ChangeSet, ResourceChange } from "@/lib/changes";
import { cn } from "@/lib/utils";
import { type Finding, type RecordType, type Scope, useAccounts, type Zone } from "./api";
import { m } from "./i18n";
import { findingText, recordTypes } from "./model";

/** A zone's state, with the phase the panel gives it. */
export function ZoneState({ zone }: { zone: Zone }) {
  return <PhaseBadge phase={phaseOf(zone)} />;
}

/** Whether a zone is signed, waits for its DS record or isn't signed. */
export function SigningBadge({ zone }: { zone: Zone }) {
  const intl = useIntl();
  const s = zone.status?.dnssec;
  if (zone.spec.mode === "external") {
    return (
      <span className="text-muted-foreground">
        {intl.formatMessage(m("dns.dnssec.byProvider"))}
      </span>
    );
  }
  if (s?.waiting) {
    return <Badge variant="warning">{intl.formatMessage(m("dns.dnssec.badgeWaiting"))}</Badge>;
  }
  if (s?.signed) {
    return <Badge variant="success">{intl.formatMessage(m("dns.dnssec.badgeSigned"))}</Badge>;
  }
  return <Badge variant="outline">{intl.formatMessage(m("dns.dnssec.badgeOff"))}</Badge>;
}

/**
 * A DNS name that may wrap after each of its dots, so a narrow column
 * breaks it between labels rather than inside one, as in "www.review-examp"
 * and "le.net". What holds it should wrap anywhere, for a label too long
 * for the line by itself.
 */
export function DnsName({ name }: { name: string }) {
  const labels = name.split(".");
  const last = labels.pop();
  const parts: ReactNode[] = [];
  let at = 0;
  for (const label of labels) {
    at += label.length + 1;
    parts.push(`${label}.`, <wbr key={at} />);
  }
  parts.push(last);
  return parts;
}

/** Copies a value, saying so, for DS records, name servers and the like. */
export function CopyButton({ value, label }: { value: string; label: string }) {
  const intl = useIntl();
  const [copied, setCopied] = useState(false);
  const failed = () => toast.error(intl.formatMessage(m("dns.copy.failed")));
  const name = copied ? intl.formatMessage(m("dns.copy.done")) : label;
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
          navigator.clipboard.writeText(value).then(() => setCopied(true), failed);
        }}
      >
        {copied ? <Check aria-hidden="true" /> : <Copy aria-hidden="true" />}
      </Button>
    </Tooltip>
  );
}

/** A finding of the linter, with its severity. */
export function FindingLine({ finding, className }: { finding: Finding; className?: string }) {
  const intl = useIntl();
  const error = finding.severity === "error";
  const Icon = error ? CircleAlert : TriangleAlert;
  return (
    <p className={cn("flex items-start gap-1.5 text-xs", className)}>
      <Icon
        className={cn("mt-px size-3.5 shrink-0", error ? "text-danger" : "text-warning")}
        aria-hidden="true"
      />
      <span>
        {intl.formatMessage(m("dns.lint.line"), {
          severity: finding.severity,
          text: findingText(intl, finding),
          hidden: (chunks: ReactNode[]) => (
            <span key="severity" className="sr-only">
              {chunks}
            </span>
          ),
        })}
      </span>
    </p>
  );
}

/** A choice of record type. */
export function TypeSelect({
  value,
  onChange,
  label,
  types = recordTypes,
  className,
  id,
}: {
  value: RecordType;
  onChange: (type: RecordType) => void;
  label: string;
  types?: readonly RecordType[];
  className?: string;
  id?: string;
}) {
  return (
    <Select value={value} onValueChange={(v) => onChange(v as RecordType)}>
      <SelectTrigger aria-label={label} className={className} {...(id ? { id } : {})}>
        <SelectValue />
      </SelectTrigger>
      <SelectContent>
        {types.map((t) => (
          <SelectItem key={t} value={t}>
            <span translate="no">{t}</span>
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  );
}

/** A scope as a select's value: server, or the account's ID. */
export function scopeValue(scope: Scope): string {
  return scope.level === "server" ? "server" : `${scope.level}:${scope.id ?? ""}`;
}

function scopeOf(value: string): Scope {
  if (value === "server") {
    return { level: "server" };
  }
  const cut = value.indexOf(":");
  return { level: value.slice(0, cut) as Scope["level"], id: value.slice(cut + 1) };
}

/**
 * Who something new belongs to: the person's own account when that is
 * where they belong, or an account they look after, or the server. initial
 * chooses one up front, as a scope's select value, such as the account a
 * screen was opened from.
 */
export function useOwnerChoice(serverAllowed = true, initial?: string) {
  const { session } = useSession();
  const allowed = usePermission();
  const home = session?.user.home;
  const own = home?.level === "account" && home.id ? home : null;
  const accounts = useAccounts(!own && allowed("core.account.read"));
  const server = serverAllowed && (!home || home.level === "server");
  const options = useMemo(() => {
    if (own) {
      return [{ value: scopeValue(own as Scope), label: null as string | null }];
    }
    const list = (accounts.data ?? [])
      .filter((a) => !a.deletedAt)
      .map((a) => ({ value: `account:${a.id}`, label: a.spec.name as string | null }))
      .sort((a, b) => (a.label ?? "").localeCompare(b.label ?? ""));
    return server ? [{ value: "server", label: null }, ...list] : list;
  }, [own, accounts.data, server]);
  const [chosen, setChosen] = useState<string | null>(initial ?? null);
  // Someone who belongs to an account makes things there alone.
  const value = (own ? null : chosen) ?? options[0]?.value ?? "";
  return {
    value,
    scope: value ? scopeOf(value) : null,
    options,
    fixed: own !== null,
    pending: accounts.isLoading,
    // Someone who may not list the accounts is offered the rest instead.
    error: accounts.isError && !isForbidden(accounts.error) ? accounts.error : null,
    retry: () => void accounts.refetch(),
    setValue: setChosen,
  };
}

/** The field that asks who something new belongs to. */
export function OwnerField({
  owner,
  label,
  description,
}: {
  owner: ReturnType<typeof useOwnerChoice>;
  label: string;
  description?: string;
}) {
  const intl = useIntl();
  if (owner.fixed) {
    return null;
  }
  if (owner.error) {
    return (
      <ErrorState
        title={intl.formatMessage(m("dns.owner.failed"))}
        error={owner.error}
        onRetry={owner.retry}
      />
    );
  }
  return (
    <Field label={label} {...(description ? { description } : {})}>
      {(control) => (
        <Select value={owner.value} onValueChange={owner.setValue} disabled={owner.pending}>
          <SelectTrigger {...control} className="max-w-md">
            <SelectValue placeholder={intl.formatMessage(m("dns.owner.choose"))} />
          </SelectTrigger>
          <SelectContent>
            {owner.options.map((o) => (
              <SelectItem key={o.value} value={o.value}>
                {o.label ?? intl.formatMessage(m("dns.owner.server"))}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      )}
    </Field>
  );
}

/** Who a zone belongs to, in words. */
export function useOwnerName() {
  const intl = useIntl();
  const allowed = usePermission();
  const accounts = useAccounts(allowed("core.account.read"));
  return useCallback(
    (scope: Scope) => {
      if (scope.level === "server") {
        return intl.formatMessage(m("dns.owner.server"));
      }
      const account = accounts.data?.find((a) => a.id === scope.id);
      return account?.spec.name ?? scope.id ?? "";
    },
    [intl, accounts.data],
  );
}

/** A change that is previewed and applied through the change dialog. */
export interface DnsChange {
  title: string;
  description?: string;
  send: (options: ChangeOptions) => Promise<ChangeSet>;
  /** What has to be typed before it applies, as for deleting a zone. */
  confirmText?: string;
  /** Whether the change carries secret values, which previews don't keep. */
  carriesSecrets?: boolean;
  onApplied?: (applied: ChangeSet) => void;
  /** Keeps the dialog open until the change is done, to show what it returned. */
  wait?: boolean;
  renderOutput?: (change: ResourceChange) => ReactNode;
}

/**
 * Takes changes through their preview: start one and the dialog shows
 * what it does, then applies it. One dialog serves a screen's changes.
 */
export function useDnsChange(): { start: (change: DnsChange) => void; dialog: ReactNode } {
  const labels = useKindLabels();
  const [current, setCurrent] = useState<DnsChange | null>(null);
  const [open, setOpen] = useState(false);
  const flow = useChangeFlow({
    onApplied: (applied) => current?.onApplied?.(applied),
    ...(current?.wait ? { keep: true } : {}),
  } satisfies FlowOptions);
  const start = useCallback(
    (change: DnsChange) => {
      setCurrent(change);
      setOpen(true);
      flow
        .preview({
          send: change.send,
          ...(change.carriesSecrets ? { carriesSecrets: true } : {}),
        })
        .catch(() => {
          // What kept the change from planning shows in the dialog.
        });
    },
    [flow],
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
      flow={flow}
      kindLabel={labels.kind}
      resourceName={labels.resourceName}
      {...(current.confirmText ? { confirmText: current.confirmText } : {})}
      {...(current.renderOutput ? { renderOutput: current.renderOutput } : {})}
    />
  ) : null;
  return { start, dialog };
}
