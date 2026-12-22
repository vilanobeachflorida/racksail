import { ExternalLink } from "lucide-react";
import { lazy, Suspense, useEffect, useState } from "react";
import { type IntlShape, type PrimitiveType, useIntl } from "react-intl";
import type { ChangeFlow } from "@/app/screens/changes/flow";
import type { Phase } from "@/app/screens/resources/kinds";
import { PhaseBadge } from "@/app/screens/resources/values";
import { Alert, Badge } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Input, Textarea } from "@/design/components/ui/input";
import { ApiError } from "@/lib/api/client";
import { errorMessage, problemMessage } from "@/lib/errors";
import { whenIdle } from "@/lib/idle";
import { messages as m } from "./messages";
import {
  type AppStatus,
  type ContainerState,
  type Owner,
  parseVars,
  stateTone,
  stoppingContainer,
  type Warning,
  type WebState,
} from "./model";

/** A container's state, and its health when its health check says something. */
export function StateBadge({
  container,
  stopping = false,
}: {
  container: ContainerState | undefined;
  /** Whether its owner's status says it keeps stopping, which its state at one moment hides. */
  stopping?: boolean;
}) {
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
      {stopping ? <Badge variant="danger">{intl.formatMessage(m.keepsStopping)}</Badge> : null}
    </span>
  );
}

/**
 * An app's state at a glance: its container's, with whether it keeps
 * stopping, and the app's phase when applying it failed or it doesn't
 * work for another reason, which the container's state alone hides.
 */
export function AppState({ status, phase }: { status: AppStatus; phase: Phase }) {
  if (!status.container) {
    return <PhaseBadge phase={phase} />;
  }
  const stopping = stoppingContainer(status) === status.container.name;
  return (
    <>
      <StateBadge container={status.container} stopping={stopping} />
      {!stopping && (phase === "failed" || phase === "degraded") ? (
        <PhaseBadge phase={phase} />
      ) : null}
    </>
  );
}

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

/** An owner from the value of the owner field. */
export function ownerOf(value: string): Owner {
  return value === "server" ? { level: "server" } : { level: "account", id: value };
}

/** The value of the owner field for an owner. */
export function ownerValue(owner: Owner): string {
  return owner.level === "server" ? "server" : (owner.id ?? "");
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

/** An engine as statuses name it, in words: docker, podman, or podman:<user> for an account's own. */
export function engineLabel(intl: IntlShape, engine: string | undefined): string {
  if (!engine) {
    return "";
  }
  const [runtime, user] = engine.split(":");
  return user
    ? intl.formatMessage(m.engineAccount, { account: user })
    : intl.formatMessage(m.engineRuntimeName, { runtime: runtime ?? "" });
}

/** What the firewall lets through to a published port. */
export function firewall(
  intl: IntlShape,
  open: boolean | undefined,
  from: readonly string[] | null | undefined,
) {
  if (!open) {
    return intl.formatMessage(m.firewallValue, { state: "closed", from: "" });
  }
  return from?.length
    ? intl.formatMessage(m.firewallValue, {
        state: "some",
        from: intl.formatList(from, { type: "conjunction" }),
      })
    : intl.formatMessage(m.firewallValue, { state: "everyone", from: "" });
}

/** A link to a web interface, which opens apart from the panel. */
export function WebLink({ url }: { url: string }) {
  return (
    <a
      href={url}
      target="_blank"
      rel="noreferrer"
      className="inline-flex items-center gap-1 text-primary underline-offset-4 hover:underline"
    >
      <span className="truncate" translate="no">
        {url.replace(/^https?:\/\//, "")}
      </span>
      <ExternalLink className="size-3.5 shrink-0" aria-hidden="true" />
    </a>
  );
}

export interface ReviewDialogProps {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  /** What the change is, such as the app it installs. */
  title: string;
  flow: ChangeFlow;
}

const load = () => import("./review-dialog");
const Loaded = lazy(load);

/**
 * The change dialog the module's forms send their changes to. A form needs
 * it only once it's sent, so its code, the change preview's and the job
 * log's, loads when the browser is first idle after the form shows, or as
 * the dialog opens, rather than with the form.
 */
export function ReviewDialog(props: ReviewDialogProps) {
  // Once open, it stays mounted, so it closes as it would have.
  const [opened, setOpened] = useState(props.open);
  if (props.open && !opened) {
    setOpened(true);
  }
  // A load that fails here is tried again as the dialog opens.
  useEffect(() => whenIdle(() => void load().catch(() => {})), []);
  return opened ? (
    <Suspense fallback={null}>
      <Loaded {...props} />
    </Suspense>
  ) : null;
}
