import { Link } from "@tanstack/react-router";
import { ExternalLink } from "lucide-react";
import type { ReactNode } from "react";
import { useIntl } from "react-intl";
import { Badge } from "@/design/components/ui/display";
import { type Status, StatusDot } from "@/design/components/ui/states";
import { type Coded, codedText } from "@/lib/coded";
import { useFormat } from "@/lib/format";
import type { FieldHint } from "@/lib/forms/model";
import { humanize } from "@/lib/forms/model";
import { type JSONSchema, resolveRef, schemaTypes } from "@/lib/schema";
import { resourceMessages as m } from "../messages";
import { type Kind, kindOfId, type Phase, resourcePath } from "./kinds";
import { specWords, type ValueWords } from "./words";

/** The dot each phase shows as, wherever a resource's phase shows. */
export const phaseStatus: Record<Phase, Status> = {
  pending: "pending",
  applying: "pending",
  ready: "ok",
  degraded: "warning",
  failed: "error",
  deleting: "off",
};

/** A resource's phase, as a dot with its name, so the state never rests on color alone. */
export function PhaseBadge({ phase, className }: { phase: Phase; className?: string }) {
  const intl = useIntl();
  return (
    <StatusDot
      status={phaseStatus[phase] ?? "unknown"}
      label={intl.formatMessage(m.phase, { phase })}
      {...(className ? { className } : {})}
    />
  );
}

/** A moment, relative when recent, with the full date on hover. */
export function When({ time }: { time: string | undefined }) {
  const f = useFormat();
  if (!time) {
    return null;
  }
  const date = new Date(time);
  return (
    <time dateTime={time} title={f.dateTime(date)}>
      {f.relative(date)}
    </time>
  );
}

/** How long something took, in its two largest units, marked up as the duration it is. */
export function Duration({ seconds }: { seconds: number }) {
  const f = useFormat();
  return <time dateTime={`PT${Math.max(0, Math.round(seconds))}S`}>{f.duration(seconds)}</time>;
}

/** A link to a resource the panel knows by its ID, or the ID as it is. */
export function ResourceLink({ id, kinds }: { id: string; kinds: readonly Kind[] }) {
  const kind = kindOfId(kinds, id);
  if (!kind || kind.ui.hidden) {
    return <code className="font-mono text-xs">{id}</code>;
  }
  return (
    <Link
      to={resourcePath(kind, id)}
      className="rounded-sm font-mono text-primary text-xs underline-offset-4 hover:underline focus-visible:focus-ring"
    >
      {id}
    </Link>
  );
}

const urlPattern = /^https?:\/\/\S+$/i;

/** A value of a list's column, shown in the column's format. */
export function ColumnValue({
  value,
  format,
  kinds,
}: {
  value: unknown;
  format: string | undefined;
  kinds: readonly Kind[];
}): ReactNode {
  const intl = useIntl();
  const f = useFormat();
  if (value === undefined || value === null || value === "") {
    return <span className="text-muted-foreground">{intl.formatMessage(m.none)}</span>;
  }
  // Yes or no, in whatever format the column has: a switch has no words of
  // its own to show.
  if (typeof value === "boolean") {
    const word = intl.formatMessage(value ? m.yes : m.no);
    return format === "badge" ? <Badge variant="neutral">{word}</Badge> : word;
  }
  switch (format) {
    case "status":
      return typeof value === "string" ? <PhaseBadge phase={value as Phase} /> : String(value);
    case "date":
      return typeof value === "string" ? <When time={value} /> : String(value);
    case "bytes":
      return typeof value === "number" ? f.bytes(value) : String(value);
    case "duration":
      return typeof value === "number" ? <Duration seconds={value} /> : String(value);
    case "badge": {
      const items = Array.isArray(value) ? value : [value];
      return (
        <span className="flex flex-wrap gap-1">
          {items.map((item) => (
            <Badge key={String(item)} variant="neutral" className="font-mono">
              {String(item)}
            </Badge>
          ))}
        </span>
      );
    }
    case "link":
      if (typeof value === "string" && urlPattern.test(value)) {
        return (
          <a
            href={value}
            target="_blank"
            rel="noopener noreferrer"
            translate="no"
            className="inline-flex min-w-0 items-center gap-1 break-all rounded-sm text-primary underline-offset-4 hover:underline focus-visible:focus-ring"
          >
            {value}
            <ExternalLink className="size-3 shrink-0" aria-hidden="true" />
          </a>
        );
      }
      if (typeof value === "string" && kindOfId(kinds, value)) {
        return <ResourceLink id={value} kinds={kinds} />;
      }
      return String(value);
  }
  return <PlainValue value={value} />;
}

/** A value with no schema to go by. */
function PlainValue({ value }: { value: unknown }): ReactNode {
  const intl = useIntl();
  if (typeof value === "boolean") {
    return intl.formatMessage(value ? m.yes : m.no);
  }
  if (typeof value === "number") {
    return intl.formatNumber(value);
  }
  if (typeof value === "string") {
    return value;
  }
  if (Array.isArray(value)) {
    const items = value.map(itemName);
    return items.every((item) => item !== undefined) ? (
      items.join(", ")
    ) : (
      <code className="break-all font-mono text-xs" translate="no">
        {value.map((v) => itemName(v) ?? JSON.stringify(v)).join(", ")}
      </code>
    );
  }
  return (
    <code className="whitespace-pre-wrap break-all font-mono text-xs" translate="no">
      {JSON.stringify(value, null, 2)}
    </code>
  );
}

/**
 * What an item of a list is called: itself, or an object's name, title or
 * ID, as a name server's host is called by its name. Other objects have
 * nothing to show but their JSON.
 */
function itemName(item: unknown): string | undefined {
  if (item === null || typeof item !== "object") {
    return String(item);
  }
  const fields = item as Record<string, unknown>;
  const name = ["name", "title", "id"].map((key) => fields[key]).find((v) => typeof v === "string");
  return typeof name === "string" && name !== "" ? name : undefined;
}

export interface ValueContext {
  kind: Kind;
  kinds: readonly Kind[];
  /** The document $refs resolve against. */
  root: JSONSchema;
  hints: Record<string, FieldHint>;
  /** Whose words the fields take in the kind's catalog: the spec's unless said otherwise. */
  words?: ValueWords;
}

/**
 * A value as its schema and hints describe it: text, numbers in the
 * person's locale, yes or no, links to resources and addresses, lists,
 * nested settings, and secrets only as whether they're set.
 */
export function SchemaValue({
  value,
  schema,
  path: at,
  context,
  refs = {},
}: {
  value: unknown;
  schema: JSONSchema | undefined;
  path: string;
  context: ValueContext;
  /** Where each $ref this value is inside starts. */
  refs?: Readonly<Record<string, string>>;
}): ReactNode {
  const intl = useIntl();
  const f = useFormat();
  // A schema inside itself, such as a message's digest of messages, takes
  // the words and hints of where it starts.
  const ref = schema?.$ref;
  const start = ref === undefined ? undefined : refs[ref];
  const path = start ?? at;
  const within = ref === undefined || start !== undefined ? refs : { ...refs, [ref]: path };
  const hint = context.hints[path] ?? {};
  const choice = (v: string) =>
    (context.words ?? specWords(intl, context.kind.name)).choice(path, v);
  if (hint.sensitive) {
    return (
      <span className="text-muted-foreground italic">
        {intl.formatMessage(value ? m.secretSet : m.secretUnset)}
      </span>
    );
  }
  let s: JSONSchema | undefined;
  try {
    s = schema ? resolveRef(schema, context.root) : undefined;
  } catch {
    s = undefined;
  }
  // Settings that are off are left out of a spec, so a missing switch is off.
  if (value === undefined && s && schemaTypes(s).includes("boolean")) {
    return intl.formatMessage(m.no);
  }
  if (
    value === undefined ||
    value === null ||
    value === "" ||
    (Array.isArray(value) && value.length === 0)
  ) {
    return <span className="text-muted-foreground">{intl.formatMessage(m.none)}</span>;
  }
  if (hint.widget === "resource" && typeof value === "string") {
    return <ResourceLink id={value} kinds={context.kinds} />;
  }
  if (typeof value === "string") {
    if (s?.format === "date-time") {
      return <When time={value} />;
    }
    if ((s?.format === "uri" || s?.format === "url") && urlPattern.test(value)) {
      return <ColumnValue value={value} format="link" kinds={context.kinds} />;
    }
    if (hint.widget === "code" || hint.widget === "textarea") {
      return (
        <pre className="whitespace-pre-wrap break-all rounded-md bg-surface-sunken p-2 font-mono text-xs">
          {value}
        </pre>
      );
    }
    // One of a field's choices without words of its own shows as its
    // value, the panel's English for it.
    return <span className="break-words">{(s?.enum && choice(value)) || value}</span>;
  }
  if (typeof value === "number") {
    if (hint.widget === "size") {
      return f.bytes(value);
    }
    if (hint.widget === "duration") {
      return <Duration seconds={value} />;
    }
    return intl.formatNumber(value);
  }
  if (typeof value === "boolean") {
    return intl.formatMessage(value ? m.yes : m.no);
  }
  if (Array.isArray(value)) {
    const item = s?.items;
    if (value.every((v) => typeof v !== "object")) {
      let choices = false;
      try {
        choices = item ? Boolean(resolveRef(item, context.root).enum) : false;
      } catch {
        choices = false;
      }
      return (
        <ul className="flex flex-wrap gap-1">
          {value.map((v, i) => {
            const named = choices ? choice(String(v)) : undefined;
            return (
              // Values can repeat, so their place keeps them apart.
              // biome-ignore lint/suspicious/noArrayIndexKey: items have no identity of their own
              <li key={i}>
                {named ? (
                  <Badge variant="neutral">{named}</Badge>
                ) : (
                  <Badge variant="neutral" className="font-mono" translate="no">
                    {String(v)}
                  </Badge>
                )}
              </li>
            );
          })}
        </ul>
      );
    }
    return (
      <ol className="flex flex-col gap-2">
        {value.map((v, i) => (
          // biome-ignore lint/suspicious/noArrayIndexKey: items have no identity of their own
          <li key={i} className="rounded-md border border-border p-2">
            <SchemaValue
              value={v}
              schema={item}
              path={`${path}[]`}
              context={context}
              refs={within}
            />
          </li>
        ))}
      </ol>
    );
  }
  if (typeof value === "object") {
    return <SchemaFields value={value} schema={s} base={path} context={context} refs={within} />;
  }
  return <PlainValue value={value} />;
}

/** The fields of an object, labelled as its kind's form labels them. */
export function SchemaFields({
  value,
  schema,
  base,
  context,
  only,
  refs,
}: {
  value: unknown;
  schema: JSONSchema | undefined;
  base: string;
  context: ValueContext;
  /** Shows just these properties, in this order. */
  only?: readonly string[];
  /** Where each $ref the fields are inside starts. */
  refs?: Readonly<Record<string, string>>;
}) {
  const intl = useIntl();
  const record =
    value !== null && typeof value === "object" ? (value as Record<string, unknown>) : {};
  const properties = schema?.properties ?? {};
  // A message with its error code, such as why a build failed, is said in
  // the person's language, with the values it names in it.
  const coded = "message" in properties && "code" in properties;
  const keys = (
    only ?? [
      ...Object.keys(properties).sort(
        (a, b) =>
          (context.hints[join(base, a)]?.order ?? 0) - (context.hints[join(base, b)]?.order ?? 0),
      ),
      // Fields the schema doesn't know show too, as the server sent them.
      ...Object.keys(record).filter((k) => !(k in properties)),
    ]
  ).filter((k) => !(coded && k === "params"));
  return (
    <dl className="grid gap-x-6 gap-y-3 sm:grid-cols-[minmax(10rem,auto)_1fr]">
      {keys.map((key) => {
        const path = join(base, key);
        const child = properties[key];
        const label =
          (context.words ?? specWords(intl, context.kind.name)).label(path) ??
          (child && !schemaTypes(child).includes("object") ? child.title : undefined) ??
          humanize(key);
        return (
          <div key={path} className="contents">
            <dt className="font-medium text-muted-foreground text-sm">{label}</dt>
            <dd className="min-w-0 text-sm">
              {coded &&
              key === "message" &&
              typeof record.message === "string" &&
              record.message ? (
                <span className="break-words">{codedText(intl, codedOf(record))}</span>
              ) : (
                <SchemaValue
                  value={record[key]}
                  schema={child}
                  path={path}
                  context={context}
                  {...(refs ? { refs } : {})}
                />
              )}
            </dd>
          </div>
        );
      })}
    </dl>
  );
}

/** The message, code and values of an object that says a coded message. */
function codedOf(record: Record<string, unknown>): Coded {
  const { code, message, params } = record;
  return {
    code: typeof code === "string" ? code : null,
    message: typeof message === "string" ? message : null,
    params:
      params !== null && typeof params === "object" ? (params as Record<string, unknown>) : null,
  };
}

function join(base: string, key: string): string {
  return base === "" ? key : `${base}.${key}`;
}
