import { KeyRound, Plus, Trash2 } from "lucide-react";
import { type FormEvent, type ReactNode, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { updateResource } from "@/app/screens/resources/api";
import {
  fieldLabel,
  formHints,
  type Kind,
  useKindSchemas,
  valueLabel,
} from "@/app/screens/resources/kinds";
import { ChangeDialog, type ChangeFlow, useChangeFlow } from "@/app/settings/change-flow";
import { SchemaForm } from "@/design/components/schema-form";
import { Button } from "@/design/components/ui/button";
import {
  Collapsible,
  CollapsibleContent,
  CollapsibleTrigger,
} from "@/design/components/ui/display";
import { Input } from "@/design/components/ui/input";
import { Skeleton } from "@/design/components/ui/skeleton";
import { unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import type { JSONSchema } from "@/lib/schema";
import type { Site, SiteSpec } from "../api";
import { m } from "../messages";
import { Section } from "../parts";

/** The settings each part of the screen edits, by their names in the spec. */
const parts = [
  { id: "runtime", fields: ["runtime", "framework", "root", "alwaysOn", "idleMinutes", "limits"] },
  { id: "php", fields: ["php"], stacks: ["php", "apache"] },
  { id: "environment", fields: ["env"] },
  { id: "processes", fields: ["processes"] },
  { id: "schedules", fields: ["schedules"] },
  { id: "deploys", fields: ["source", "build", "hooks", "shared", "previews"] },
  { id: "rules", fields: ["rules"] },
  { id: "container", fields: ["container"], stacks: ["container"] },
  { id: "incus", fields: ["incus"], stacks: ["incus"] },
] as const;

/** A schema with only some of a spec's fields, keeping what they refer to. */
function partOf(spec: JSONSchema, fields: readonly string[]): JSONSchema {
  const properties: Record<string, JSONSchema> = {};
  for (const f of fields) {
    const p = spec.properties?.[f];
    if (p) {
      properties[f] = p;
    }
  }
  return { ...spec, properties, required: [] };
}

function pick(spec: SiteSpec, fields: readonly string[]): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  for (const f of fields) {
    const v = (spec as Record<string, unknown>)[f];
    if (v !== undefined) {
      out[f] = v;
    }
  }
  return out;
}

/**
 * The site's settings, a part at a time: each part is a form of its own,
 * and saving one previews just that change.
 */
export function Settings({ site, kind }: { site: Site; kind: Kind }) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const schemas = useKindSchemas(kind.name);
  const flow = useChangeFlow();
  const schema = schemas.data?.spec as JSONSchema | undefined;
  const mayUpdate = allowed(`${kind.name}.update`);
  if (!schema) {
    return <Skeleton className="h-64 w-full" />;
  }
  const stack = site.spec.stack ?? "static";
  const save = (fields: readonly string[], value: unknown) => {
    const next = { ...site.spec } as Record<string, unknown>;
    for (const f of fields) {
      delete next[f];
    }
    Object.assign(next, value as Record<string, unknown>);
    void flow.preview((dryRun) =>
      updateResource(
        api,
        kind,
        site.id,
        { spec: next as SiteSpec, revision: site.revision },
        { dryRun },
      ),
    );
  };
  return (
    <div className="flex flex-col gap-4">
      {parts
        .filter((p) => !("stacks" in p) || (p.stacks as readonly string[]).includes(stack))
        .map((p) => (
          <Part
            key={p.id}
            title={intl.formatMessage(m("web.settings.part"), { part: p.id })}
            description={intl.formatMessage(m("web.settings.partHelp"), { part: p.id })}
          >
            <SchemaForm
              schema={partOf(schema, p.fields)}
              root={schema}
              hints={formHints(kind)}
              initialValue={pick(site.spec, p.fields)}
              mode="update"
              label={(field) => fieldLabel(intl, kind.name, field.path)}
              optionLabel={(field, value) => valueLabel(intl, kind.name, field.path, value)}
              submitLabel={intl.formatMessage(m("web.settings.review"))}
              busy={flow.busy}
              onSubmit={(result) => (mayUpdate ? save(p.fields, result.spec) : undefined)}
            />
            {p.id === "environment" ? <Secrets site={site} flow={flow} /> : null}
            {p.id === "rules" ? <Passwords site={site} flow={flow} /> : null}
          </Part>
        ))}
      <ChangeDialog flow={flow} />
    </div>
  );
}

/** A part of the settings, folded until someone opens it. */
function Part({
  title,
  description,
  children,
}: {
  title: string;
  description: string;
  children: ReactNode;
}) {
  const [open, setOpen] = useState(false);
  return (
    <Collapsible open={open} onOpenChange={setOpen} className="rounded-lg border border-border">
      <CollapsibleTrigger className="flex w-full flex-col items-start gap-0.5 p-4 text-start">
        <span className="font-medium">{title}</span>
        <span className="text-muted-foreground text-sm">{description}</span>
      </CollapsibleTrigger>
      <CollapsibleContent className="border-border border-t p-4">{children}</CollapsibleContent>
    </Collapsible>
  );
}

const variablePattern = /^[A-Za-z_][A-Za-z0-9_]{0,127}$/;

/** The site's encrypted variables: their names, setting one and taking one away. */
function Secrets({ site, flow }: { site: Site; flow: ChangeFlow }) {
  const intl = useIntl();
  const api = useApi();
  const [name, setName] = useState("");
  const [value, setValue] = useState("");
  const [invalid, setInvalid] = useState(false);
  const names = site.spec.secretNames ?? [];
  const add = (e: FormEvent) => {
    e.preventDefault();
    if (!variablePattern.test(name) || value === "") {
      setInvalid(true);
      return;
    }
    setInvalid(false);
    const n = name;
    const v = value;
    setName("");
    setValue("");
    void flow.preview(
      (dryRun) =>
        unwrap(
          api.PUT("/api/v1/web/sites/{id}/secrets/{name}", {
            params: { path: { id: site.id, name: n }, query: { dryRun } },
            body: { value: v },
          }),
        ),
      { resend: true },
    );
  };
  return (
    <Section
      title={intl.formatMessage(m("web.secrets.title"))}
      description={intl.formatMessage(m("web.secrets.help"))}
    >
      {names.length > 0 ? (
        <ul className="flex flex-col divide-y divide-border rounded-lg border border-border">
          {names.map((n) => (
            <li key={n} className="flex items-center gap-3 p-2 ps-3">
              <span className="flex-1 font-mono text-sm">{n}</span>
              <span className="text-muted-foreground text-xs">
                {intl.formatMessage(m("web.secrets.hidden"))}
              </span>
              <Button
                variant="ghost"
                size="icon-sm"
                aria-label={intl.formatMessage(m("web.secrets.remove"), { name: n })}
                onClick={() =>
                  void flow.preview((dryRun) =>
                    unwrap(
                      api.DELETE("/api/v1/web/sites/{id}/secrets/{name}", {
                        params: { path: { id: site.id, name: n }, query: { dryRun } },
                      }),
                    ),
                  )
                }
              >
                <Trash2 aria-hidden="true" />
              </Button>
            </li>
          ))}
        </ul>
      ) : null}
      <form className="flex flex-wrap items-start gap-2" onSubmit={add} noValidate>
        <Input
          className="w-56 font-mono"
          value={name}
          onChange={(e) => setName(e.target.value.trim())}
          placeholder="API_KEY"
          translate="no"
          aria-label={intl.formatMessage(m("web.secrets.name"))}
          aria-invalid={invalid}
        />
        <Input
          className="min-w-56 flex-1"
          type="password"
          autoComplete="off"
          value={value}
          onChange={(e) => setValue(e.target.value)}
          aria-label={intl.formatMessage(m("web.secrets.value"))}
        />
        <Button type="submit" variant="outline">
          <Plus aria-hidden="true" />
          {intl.formatMessage(m("web.secrets.add"))}
        </Button>
      </form>
      {invalid ? (
        <p className="text-danger text-xs">{intl.formatMessage(m("web.secrets.invalid"))}</p>
      ) : null}
    </Section>
  );
}

const userPattern = /^[^\s:]{1,64}$/;

/** Who may open the site's protected paths: setting someone's password, or taking them away. */
function Passwords({ site, flow }: { site: Site; flow: ChangeFlow }) {
  const intl = useIntl();
  const api = useApi();
  const paths = site.spec.rules?.protected ?? [];
  const [path, setPath] = useState(paths[0]?.path ?? "/");
  const [username, setUsername] = useState("");
  const [password, setPassword] = useState("");
  const [invalid, setInvalid] = useState(false);
  const send = (body: { path: string; username: string; password?: string }) =>
    void flow.preview(
      (dryRun) =>
        unwrap(
          api.PUT("/api/v1/web/sites/{id}/passwords", {
            params: { path: { id: site.id }, query: { dryRun } },
            body,
          }),
        ),
      // Passwords aren't kept with a preview, so applying sends them again.
      { resend: true },
    );
  const set = (e: FormEvent) => {
    e.preventDefault();
    if (!path.startsWith("/") || !userPattern.test(username) || password.length < 8) {
      setInvalid(true);
      return;
    }
    setInvalid(false);
    const body = { path, username, password };
    setUsername("");
    setPassword("");
    send(body);
  };
  return (
    <Section
      title={intl.formatMessage(m("web.passwords.title"))}
      description={intl.formatMessage(m("web.passwords.help"))}
    >
      {paths.length > 0 ? (
        <ul className="flex flex-col divide-y divide-border rounded-lg border border-border">
          {paths.flatMap((p) =>
            (p.users ?? []).map((user) => (
              <li key={`${p.path}:${user}`} className="flex items-center gap-3 p-2 ps-3">
                <span className="font-mono text-sm">{p.path}</span>
                <span className="flex-1 text-sm">{user}</span>
                <Button
                  variant="ghost"
                  size="icon-sm"
                  aria-label={intl.formatMessage(m("web.passwords.remove"), { user, path: p.path })}
                  onClick={() => send({ path: p.path, username: user })}
                >
                  <Trash2 aria-hidden="true" />
                </Button>
              </li>
            )),
          )}
        </ul>
      ) : (
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(m("web.passwords.none"))}
        </p>
      )}
      <form className="flex flex-wrap items-start gap-2" onSubmit={set} noValidate>
        <Input
          className="w-40 font-mono"
          value={path}
          onChange={(e) => setPath(e.target.value.trim())}
          aria-label={intl.formatMessage(m("web.passwords.path"))}
          aria-invalid={invalid}
        />
        <Input
          className="w-40"
          value={username}
          autoComplete="off"
          onChange={(e) => setUsername(e.target.value.trim())}
          aria-label={intl.formatMessage(m("web.passwords.user"))}
          aria-invalid={invalid}
        />
        <Input
          className="min-w-40 flex-1"
          type="password"
          autoComplete="new-password"
          value={password}
          onChange={(e) => setPassword(e.target.value)}
          aria-label={intl.formatMessage(m("web.passwords.password"))}
          aria-invalid={invalid}
        />
        <Button type="submit" variant="outline">
          <KeyRound aria-hidden="true" />
          {intl.formatMessage(m("web.passwords.set"))}
        </Button>
      </form>
      {invalid ? (
        <p className="text-danger text-xs">{intl.formatMessage(m("web.passwords.invalid"))}</p>
      ) : null}
    </Section>
  );
}
