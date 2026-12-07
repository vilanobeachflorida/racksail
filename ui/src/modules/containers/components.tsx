import { useId, useMemo, useState } from "react";
import { type IntlShape, type PrimitiveType, useIntl } from "react-intl";
import { useAccountNames } from "@/app/identity/grants";
import { useSession } from "@/app/identity/session";
import { type Resource, resourceTitle, useKinds } from "@/app/screens/resources/kinds";
import { isForbidden, useResourceList } from "@/app/screens/resources/queries";
import { Checkbox, Switch } from "@/design/components/ui/choice";
import { Alert, Badge } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Input, Textarea } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { ApiError } from "@/lib/api/client";
import { errorMessage, problemMessage } from "@/lib/errors";
import { messages as m, selectKey } from "./messages";
import {
  type ContainerState,
  type Owner,
  parseVars,
  type Risk,
  stateTone,
  type Warning,
  type WebState,
} from "./model";

/**
 * Who a resource belongs to, in words: the server, or its account by name,
 * from the accounts the person can see or their own, and by its ID only
 * when neither names it.
 */
export function OwnerText({ resource }: { resource: Resource }) {
  const intl = useIntl();
  const names = useAccountNames();
  const { session } = useSession();
  const id = resource.scope.id ?? "";
  const own = session?.accounts?.find((a) => a.id === id);
  const name = names.get(id) ?? (own ? `${own.name} (${own.slug})` : id);
  return (
    <span className="text-muted-foreground text-sm">
      {resource.scope.level === "server"
        ? intl.formatMessage(m.ownerServer)
        : intl.formatMessage(m.ownerAccount, { name })}
    </span>
  );
}

/** A container's state, and its health when its health check says something. */
export function StateBadge({ container }: { container: ContainerState | undefined }) {
  const intl = useIntl();
  const tone = stateTone(container?.state, container?.health);
  return (
    <span className="inline-flex flex-wrap gap-1">
      <Badge variant={tone}>{intl.formatMessage(m.state, { state: container?.state ?? "" })}</Badge>
      {container?.health && container.state === "running" ? (
        <Badge variant={container.health === "unhealthy" ? "danger" : "outline"}>
          {intl.formatMessage(m.health, { health: container.health })}
        </Badge>
      ) : null}
    </span>
  );
}

/** A checkbox with its label beside it, and help under it. */
/** How to sign in to a private registry, as a form edits it. */
export interface RegistryDraft {
  server: string;
  username: string;
  password: string;
}

/**
 * The registry an app's or a stack's private images come from, who signs
 * in and the password or token, which is never shown again: kept says one
 * is saved for the registry typed, which an empty password keeps.
 */
export function RegistryFields({
  value,
  onChange,
  kept,
  bad,
}: {
  value: RegistryDraft;
  onChange: (value: RegistryDraft) => void;
  kept: boolean;
  bad: boolean;
}) {
  const intl = useIntl();
  return (
    <fieldset className="flex flex-col gap-2">
      <legend className="font-medium text-sm">{intl.formatMessage(m.registry)}</legend>
      <p className="text-muted-foreground text-sm">{intl.formatMessage(m.registryHelp)}</p>
      <div className="flex flex-wrap gap-4">
        <Field
          label={intl.formatMessage(m.registryServer)}
          error={bad ? intl.formatMessage(m.registryBad) : undefined}
        >
          <Input
            value={value.server}
            onChange={(e) => onChange({ ...value, server: e.target.value })}
            spellCheck={false}
            autoComplete="off"
            translate="no"
            className="w-56 font-mono"
            placeholder="ghcr.io"
          />
        </Field>
        <Field label={intl.formatMessage(m.registryUser)}>
          <Input
            value={value.username}
            onChange={(e) => onChange({ ...value, username: e.target.value })}
            spellCheck={false}
            autoComplete="off"
            translate="no"
            className="w-48"
          />
        </Field>
        <Field
          label={intl.formatMessage(m.registryPassword)}
          description={kept ? intl.formatMessage(m.registryKept) : undefined}
        >
          <Input
            type="password"
            value={value.password}
            onChange={(e) => onChange({ ...value, password: e.target.value })}
            autoComplete="new-password"
            className="w-56"
          />
        </Field>
      </div>
    </fieldset>
  );
}

export function CheckField({
  checked,
  onChange,
  label,
  description,
  disabled,
  toggle,
}: {
  checked: boolean;
  onChange: (checked: boolean) => void;
  label: string;
  description?: string;
  disabled?: boolean;
  /** A switch rather than a checkbox, for something that shows more of the form. */
  toggle?: boolean;
}) {
  const id = useId();
  const describedBy = description ? `${id}-help` : undefined;
  return (
    <div className="flex flex-col gap-1">
      <div className="flex items-center gap-2">
        {toggle ? (
          <Switch
            id={id}
            checked={checked}
            onCheckedChange={(v) => onChange(v)}
            {...(disabled ? { disabled } : {})}
            {...(describedBy ? { "aria-describedby": describedBy } : {})}
          />
        ) : (
          <Checkbox
            id={id}
            checked={checked}
            onCheckedChange={(v) => onChange(v === true)}
            {...(disabled ? { disabled } : {})}
            {...(describedBy ? { "aria-describedby": describedBy } : {})}
          />
        )}
        <Label htmlFor={id} className="font-normal">
          {label}
        </Label>
      </div>
      {description ? (
        <p id={describedBy} className="ms-6 text-muted-foreground text-xs">
          {description}
        </p>
      ) : null}
    </div>
  );
}

/** A choice among values, each named by a message. */
export function ChoiceField<T extends string>({
  label,
  description,
  value,
  values,
  onChange,
  name,
  disabled,
}: {
  label: string;
  description?: string;
  value: T;
  values: readonly T[];
  onChange: (value: T) => void;
  /** What a value is called. */
  name: (value: T) => string;
  disabled?: boolean;
}) {
  return (
    <Field label={label} {...(description ? { description } : {})}>
      {(control) => (
        <Select value={value} onValueChange={(v) => onChange(v as T)} disabled={disabled ?? false}>
          <SelectTrigger {...control} className="max-w-md">
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {values.map((v) => (
              <SelectItem key={v} value={v}>
                {name(v)}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      )}
    </Field>
  );
}

/**
 * NAME=value lines, with the lines that aren't once the person has left
 * the field or sent the form, rather than while a line is half typed.
 */
export function VarsField({
  label,
  description,
  value,
  onChange,
  tried = false,
  secret,
}: {
  label: string;
  description: string;
  value: string;
  onChange: (value: string) => void;
  /** Whether the form was sent, which shows the lines that aren't at once. */
  tried?: boolean;
  secret?: boolean;
}) {
  const intl = useIntl();
  const [left, setLeft] = useState(false);
  const bad = left || tried ? parseVars(value).bad : [];
  return (
    <Field
      label={label}
      description={description}
      error={
        bad.length > 0
          ? intl.formatMessage(m.varsBad, {
              count: bad.length,
              lines: intl.formatList(bad.map(String), { type: "conjunction" }),
            })
          : undefined
      }
    >
      <Textarea
        value={value}
        onChange={(e) => onChange(e.target.value)}
        onBlur={() => setLeft(true)}
        spellCheck={false}
        autoComplete="off"
        translate="no"
        className={secret ? "font-mono [-webkit-text-security:disc]" : "font-mono"}
        rows={3}
      />
    </Field>
  );
}

/**
 * Who a new app or stack can belong to: the server, and the accounts the
 * person can see, with why the accounts didn't load when they didn't.
 */
export function useOwners(): {
  choices: { value: string; label: string }[];
  error: unknown;
  retry: () => void;
} {
  const intl = useIntl();
  const { session } = useSession();
  const kinds = useKinds();
  const accountKind = kinds.data?.find((k) => k.name === "core.account");
  const listed = useResourceList(accountKind);
  const choices = useMemo(() => {
    const out = [{ value: "server", label: intl.formatMessage(m.ownerServer) }];
    const seen = new Set<string>();
    for (const a of listed.data?.items ?? []) {
      seen.add(a.id);
      out.push({ value: a.id, label: resourceTitle(accountKind, a) });
    }
    for (const a of session?.accounts ?? []) {
      if (!seen.has(a.id)) {
        seen.add(a.id);
        out.push({ value: a.id, label: a.name });
      }
    }
    return out;
  }, [intl, listed.data, session?.accounts, accountKind]);
  return {
    choices,
    // Someone who may not list the accounts is offered their own instead.
    error: listed.isError && !isForbidden(listed.error) ? listed.error : null,
    retry: () => void listed.refetch(),
  };
}

/** An owner from the value of the owner field. */
export function ownerOf(value: string): Owner {
  return value === "server" ? { level: "server" } : { level: "account", id: value };
}

/** The value of the owner field for an owner. */
export function ownerValue(owner: Owner): string {
  return owner.level === "server" ? "server" : (owner.id ?? "");
}

/** Who a new app or stack belongs to. */
export function OwnerField({
  owner,
  onChange,
  choices,
}: {
  owner: Owner;
  onChange: (owner: Owner) => void;
  choices: { value: string; label: string }[];
}) {
  const intl = useIntl();
  return (
    <Field label={intl.formatMessage(m.owner)} description={intl.formatMessage(m.ownerHelp)}>
      {(control) => (
        <Select value={ownerValue(owner)} onValueChange={(v) => onChange(ownerOf(v))}>
          <SelectTrigger {...control} className="max-w-md">
            <SelectValue placeholder={intl.formatMessage(m.choose)} />
          </SelectTrigger>
          <SelectContent>
            {choices.map((c) => (
              <SelectItem key={c.value} value={c.value}>
                {c.label}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      )}
    </Field>
  );
}

/**
 * The warnings settings come with, before they go ahead: each says what
 * the setting gives the containers and asks to be accepted.
 */
export function RiskWarnings({
  needed,
  accepted,
  onChange,
}: {
  needed: readonly Risk[];
  accepted: readonly Risk[];
  onChange: (accepted: Risk[]) => void;
}) {
  const intl = useIntl();
  if (needed.length === 0) {
    return null;
  }
  return (
    <div className="flex flex-col gap-3">
      {needed.map((risk) => (
        <Alert
          key={risk}
          tone="warning"
          title={intl.formatMessage(m.riskTitle, { risk: selectKey(risk) })}
        >
          <div className="flex flex-col gap-3">
            <p>{intl.formatMessage(m.riskBody, { risk: selectKey(risk) })}</p>
            <CheckField
              checked={accepted.includes(risk)}
              onChange={(on) =>
                onChange(on ? [...accepted, risk] : accepted.filter((r) => r !== risk))
              }
              label={intl.formatMessage(m.riskAccept)}
            />
          </div>
        </Alert>
      ))}
    </div>
  );
}

/** What kept a change from planning: the panel's message and the fields it found wrong. */
export function ProblemAlert({ error, id }: { error: unknown; id?: string }) {
  const intl = useIntl();
  const fields = error instanceof ApiError ? (error.problem.errors ?? []) : [];
  return (
    <Alert tone="danger" title={intl.formatMessage(m.problem)} {...(id ? { id } : {})}>
      <p>{errorMessage(intl, error)}</p>
      {fields.length > 0 ? (
        <ul className="mt-2 list-disc ps-5">
          {fields.map((f) => (
            <li key={`${f.location ?? ""}:${f.code}:${f.message}`}>
              {f.location ? (
                <code className="font-mono text-xs" translate="no">
                  {f.location.replace(/^body\./, "")}
                </code>
              ) : null}{" "}
              {problemMessage(intl, {
                type: "about:blank",
                code: f.code,
                detail: f.message,
                ...(f.params ? { params: f.params } : {}),
              })}
            </li>
          ))}
        </ul>
      ) : null}
    </Alert>
  );
}

/** Values the panel sent with a message, as a message takes them. */
function messageValues(
  params: Record<string, unknown> | null | undefined,
): Record<string, PrimitiveType> {
  const out: Record<string, PrimitiveType> = {};
  for (const [key, value] of Object.entries(params ?? {})) {
    out[key] =
      typeof value === "string" || typeof value === "number" || typeof value === "boolean"
        ? value
        : JSON.stringify(value);
  }
  return out;
}

/** A warning of the panel's in the person's language, or as the panel said it. */
export function warningMessage(intl: IntlShape, w: Warning): string {
  const id = `containers.warning.${w.code}`;
  if (Object.hasOwn(intl.messages, id)) {
    return intl.formatMessage({ id }, messageValues(w.params));
  }
  return w.message;
}

/** What a compose file or a template asks for that the app or stack does differently. */
export function WarningList({
  title,
  warnings,
  tone = "info",
}: {
  title: string;
  warnings: readonly Warning[] | null | undefined;
  tone?: "info" | "warning";
}) {
  const intl = useIntl();
  if (!warnings?.length) {
    return null;
  }
  return (
    <Alert tone={tone} title={title}>
      <ul className="list-disc ps-5">
        {warnings.map((w) => (
          <li key={`${w.code}:${w.message}`}>{warningMessage(intl, w)}</li>
        ))}
      </ul>
    </Alert>
  );
}

/** Why a web interface asked to be published isn't, in the person's language. */
export function webNote(intl: IntlShape, state: WebState | null | undefined): string | undefined {
  if (!state?.note) {
    return undefined;
  }
  if (!state.noteCode) {
    return state.note;
  }
  return problemMessage(intl, {
    type: "about:blank",
    code: state.noteCode,
    detail: state.note,
    params: messageValues(state.noteParams),
  });
}
