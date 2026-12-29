import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { createResource, deleteResource, updateResource } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import { Switch } from "@/design/components/ui/choice";
import { Badge } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input, Textarea } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { StatusDot } from "@/design/components/ui/states";
import { type Schemas, unwrap } from "@/lib/api/client";
import { useApi } from "@/lib/api/context";
import { codedText } from "@/lib/coded";
import { kindNames, type Provider, type ProviderSpec, type ProviderStatus, useTyped } from "./api";
import { m } from "./ids";
import { AiScreen, Gate, phaseStatus, ScreenHeader, Section, useAiChange } from "./parts";

type ProviderType = ProviderSpec["type"];
type ProviderKind = Schemas["AiProviderType"];

const builtins: readonly ProviderType[] = ["openai", "anthropic", "gemini"];

interface Draft {
  type: ProviderType;
  /** The add-on's name for its provider, for an add-on's provider. */
  addon?: string;
  name: string;
  baseUrl: string;
  apiKey: string;
  models: string;
  /** An add-on provider's settings, one name=value a line. */
  settings?: string;
  description: string;
  disabled: boolean;
}

const blank: Draft = {
  type: "openai",
  name: "",
  baseUrl: "",
  apiKey: "",
  models: "",
  description: "",
  disabled: false,
};

/** An add-on provider's settings from their lines of name=value. */
export function parseSettings(text: string): Record<string, string> {
  const out: Record<string, string> = {};
  for (const line of text.split("\n")) {
    const at = line.indexOf("=");
    const name = (at < 0 ? line : line.slice(0, at)).trim();
    if (name) {
      out[name] = at < 0 ? "" : line.slice(at + 1).trim();
    }
  }
  return out;
}

/** A provider's settings from its form; its API key is kept apart, as a secret. */
export function providerSpec(draft: Draft): ProviderSpec {
  const settings = parseSettings(draft.settings ?? "");
  const own =
    draft.type === "addon"
      ? {
          addon: draft.addon ?? "",
          ...(Object.keys(settings).length > 0 ? { settings } : {}),
        }
      : draft.baseUrl.trim()
        ? { baseUrl: draft.baseUrl.trim() }
        : {};
  return {
    type: draft.type,
    name: draft.name.trim(),
    models: draft.models
      .split(/[\s,]+/)
      .map((s) => s.trim())
      .filter(Boolean),
    ...own,
    ...(draft.description.trim() ? { description: draft.description.trim() } : {}),
    ...(draft.disabled ? { disabled: true } : {}),
  };
}

/** The add-ons' model providers, which a provider of the addon type names. */
function useAddonProviders() {
  const api = useApi();
  return useQuery({
    queryKey: ["ai", "provider-types"],
    queryFn: async () =>
      ((await unwrap(api.GET("/api/v1/ai/provider-types"))).types ?? []).filter(
        (t): t is ProviderKind & { addon: string } => t.type === "addon" && Boolean(t.addon),
      ),
    staleTime: 60_000,
  });
}

const addonValue = (name: string) => `addon:${name}`;

function ProviderForm({
  initial,
  editing,
  onSubmit,
  onCancel,
}: {
  initial: Draft;
  editing: boolean;
  onSubmit: (draft: Draft) => void;
  onCancel: () => void;
}) {
  const intl = useIntl();
  const addons = useAddonProviders().data ?? [];
  const [draft, setDraft] = useState(initial);
  const set = <K extends keyof Draft>(k: K, v: Draft[K]) => setDraft((d) => ({ ...d, [k]: v }));
  const choose = (v: string) =>
    setDraft((d) =>
      v.startsWith("addon:")
        ? { ...d, type: "addon", addon: v.slice("addon:".length), baseUrl: "" }
        : { ...d, type: v as ProviderType, addon: undefined, settings: undefined },
    );
  const chosen = draft.type === "addon" ? addonValue(draft.addon ?? "") : draft.type;
  const missing =
    draft.type === "addon" && draft.addon && !addons.some((a) => a.addon === draft.addon)
      ? [draft.addon]
      : [];
  const submit = (e: FormEvent) => {
    e.preventDefault();
    onSubmit(draft);
  };
  return (
    <Form
      className="grid gap-3 rounded-md border border-border p-4 sm:grid-cols-2"
      onSubmit={submit}
    >
      <Field label={intl.formatMessage(m("ai.providers.type"))}>
        <Select value={chosen} onValueChange={choose} disabled={editing}>
          <SelectTrigger>
            <SelectValue />
          </SelectTrigger>
          <SelectContent>
            {builtins.map((t) => (
              <SelectItem key={t} value={t}>
                {intl.formatMessage(m("ai.providers.typeName"), { type: t })}
              </SelectItem>
            ))}
            {addons.map((a) => (
              <SelectItem key={a.addon} value={addonValue(a.addon)}>
                {intl.formatMessage(m("ai.providers.addonName"), { title: a.title })}
              </SelectItem>
            ))}
            {missing.map((name) => (
              <SelectItem key={name} value={addonValue(name)}>
                {intl.formatMessage(m("ai.providers.addonName"), { title: name })}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      </Field>
      <Field
        label={intl.formatMessage(m("ai.providers.name"))}
        description={intl.formatMessage(m("ai.providers.nameHelp"))}
      >
        <Input
          value={draft.name}
          required
          disabled={editing}
          onChange={(e) => set("name", e.target.value)}
        />
      </Field>
      {draft.type === "addon" ? (
        <Field
          label={intl.formatMessage(m("ai.providers.settings"))}
          description={intl.formatMessage(m("ai.providers.settingsHelp"))}
          className="sm:col-span-2"
        >
          <Textarea
            rows={3}
            className="font-mono"
            value={draft.settings ?? ""}
            onChange={(e) => set("settings", e.target.value)}
          />
        </Field>
      ) : (
        <Field
          label={intl.formatMessage(m("ai.providers.baseUrl"))}
          description={intl.formatMessage(m("ai.providers.baseUrlHelp"))}
          className="sm:col-span-2"
        >
          <Input
            type="url"
            value={draft.baseUrl}
            onChange={(e) => set("baseUrl", e.target.value)}
          />
        </Field>
      )}
      <Field
        label={intl.formatMessage(m("ai.providers.apiKey"))}
        description={intl.formatMessage(
          editing ? m("ai.providers.apiKeyKeep") : m("ai.providers.apiKeyHelp"),
        )}
        className="sm:col-span-2"
      >
        <Input
          type="password"
          autoComplete="off"
          value={draft.apiKey}
          onChange={(e) => set("apiKey", e.target.value)}
        />
      </Field>
      <Field
        label={intl.formatMessage(m("ai.providers.models"))}
        description={intl.formatMessage(m("ai.providers.modelsHelp"))}
        className="sm:col-span-2"
      >
        <Input value={draft.models} required onChange={(e) => set("models", e.target.value)} />
      </Field>
      <Field
        label={intl.formatMessage(m("ai.providers.descriptionField"))}
        className="sm:col-span-2"
      >
        <Input value={draft.description} onChange={(e) => set("description", e.target.value)} />
      </Field>
      <div className="flex items-center gap-2">
        <Switch
          id="provider-disabled"
          checked={draft.disabled}
          onCheckedChange={(v) => set("disabled", v)}
        />
        <Label htmlFor="provider-disabled">{intl.formatMessage(m("ai.providers.disabled"))}</Label>
      </div>
      <div className="flex justify-end gap-2 sm:col-span-2">
        <Button variant="ghost" onClick={onCancel}>
          {intl.formatMessage(m("ai.cancel"))}
        </Button>
        <Button type="submit">{intl.formatMessage(m("ai.providers.save"))}</Button>
      </div>
    </Form>
  );
}

function draftOf(p: Provider): Draft {
  return {
    type: p.spec.type,
    ...(p.spec.addon ? { addon: p.spec.addon } : {}),
    ...(p.spec.settings
      ? {
          settings: Object.entries(p.spec.settings)
            .map(([k, v]) => `${k}=${v}`)
            .join("\n"),
        }
      : {}),
    name: p.spec.name,
    baseUrl: p.spec.baseUrl ?? "",
    apiKey: "",
    models: (p.spec.models ?? []).join(", "),
    description: p.spec.description ?? "",
    disabled: p.spec.disabled ?? false,
  };
}

function Providers() {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const change = useAiChange();
  const providers = useTyped<ProviderSpec, ProviderStatus>(kindNames.provider);
  const [editing, setEditing] = useState<Provider | "new" | null>(null);
  const kind = providers.kind;

  const save = (draft: Draft) => {
    if (!kind) {
      return;
    }
    const spec = providerSpec(draft);
    const secrets = draft.apiKey ? { apiKey: draft.apiKey } : undefined;
    const current = editing !== "new" ? editing : null;
    change.launch({
      title: current
        ? intl.formatMessage(m("ai.providers.changeTitle"), { name: spec.name })
        : intl.formatMessage(m("ai.providers.addTitle"), { name: spec.name }),
      carriesSecrets: secrets !== undefined,
      send: (options) =>
        current
          ? updateResource(
              api,
              kind,
              current.id,
              { spec, revision: current.resource.revision, ...(secrets ? { secrets } : {}) },
              options,
            )
          : createResource(
              api,
              kind,
              { spec, scope: { level: "server" }, ...(secrets ? { secrets } : {}) },
              options,
            ),
      onApplied: () => setEditing(null),
    });
  };

  return (
    <Gate
      pending={providers.pending}
      error={providers.error}
      failed={intl.formatMessage(m("ai.providers.failed"))}
      onRetry={() => void providers.refetch()}
    >
      <div className="mx-auto flex max-w-4xl flex-col gap-8">
        <ScreenHeader
          title={intl.formatMessage(m("ai.providers.title"))}
          description={intl.formatMessage(m("ai.providers.description"))}
          back={{ to: "/ai", label: intl.formatMessage(m("ai.overview.title")) }}
          actions={
            allowed("ai.provider.create") && editing === null ? (
              <Button aria-expanded={false} onClick={() => setEditing("new")}>
                {intl.formatMessage(m("ai.providers.add"))}
              </Button>
            ) : null
          }
        />
        {editing !== null ? (
          <ProviderForm
            key={editing === "new" ? "new" : editing.id}
            initial={editing === "new" ? blank : draftOf(editing)}
            editing={editing !== "new"}
            onSubmit={save}
            onCancel={() => setEditing(null)}
          />
        ) : null}
        <Section title={intl.formatMessage(m("ai.providers.list"))}>
          {providers.items.length === 0 ? (
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("ai.providers.empty"))}
            </p>
          ) : (
            <ul className="flex flex-col divide-y divide-border rounded-md border border-border">
              {providers.items.map((p) => (
                <li key={p.id} className="flex flex-col gap-2 px-3 py-3">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="font-medium font-mono">{p.spec.name}</span>
                    <Badge variant="outline">
                      {intl.formatMessage(m("ai.providers.typeName"), { type: p.spec.type })}
                    </Badge>
                    {p.spec.addon ? (
                      <span className="font-mono text-muted-foreground text-xs">
                        {p.spec.addon}
                      </span>
                    ) : null}
                    {p.spec.disabled ? (
                      <Badge variant="warning">{intl.formatMessage(m("ai.providers.off"))}</Badge>
                    ) : null}
                    <span className="ms-auto">
                      <StatusDot
                        status={phaseStatus(p.status?.phase)}
                        label={
                          p.status?.message
                            ? codedText(intl, p.status)
                            : intl.formatMessage(m("ai.providers.pending"))
                        }
                      />
                    </span>
                  </div>
                  {p.status?.endpoint ? (
                    <span className="break-all font-mono text-muted-foreground text-xs">
                      {p.status.endpoint}
                    </span>
                  ) : null}
                  <div className="flex flex-wrap gap-1">
                    {(p.spec.models ?? []).map((model) => (
                      <Badge key={model} variant="neutral">
                        <span className="font-mono">{model}</span>
                      </Badge>
                    ))}
                  </div>
                  <div className="flex gap-2">
                    {allowed("ai.provider.update") ? (
                      <Button size="sm" variant="outline" onClick={() => setEditing(p)}>
                        {intl.formatMessage(m("ai.providers.edit"))}
                      </Button>
                    ) : null}
                    {allowed("ai.provider.delete") && kind ? (
                      <Button
                        aria-haspopup="dialog"
                        size="sm"
                        variant="ghost"
                        onClick={() =>
                          change.launch({
                            title: intl.formatMessage(m("ai.providers.deleteTitle"), {
                              name: p.spec.name,
                            }),
                            send: (options) =>
                              deleteResource(api, kind, p.id, p.resource.revision, options),
                          })
                        }
                      >
                        {intl.formatMessage(m("ai.providers.delete"))}
                      </Button>
                    ) : null}
                  </div>
                </li>
              ))}
            </ul>
          )}
        </Section>
        {allowed("ai.terminal.open") ? (
          <Section
            title={intl.formatMessage(m("ai.providers.subscription"))}
            description={intl.formatMessage(m("ai.providers.subscription.description"))}
          >
            <Button asChild variant="outline" className="self-start">
              <Link to="/ai/terminal">{intl.formatMessage(m("ai.noModel.terminal"))}</Link>
            </Button>
          </Section>
        ) : null}
        {change.dialog}
      </div>
    </Gate>
  );
}

export default function AiProviders() {
  return (
    <AiScreen>
      <Providers />
    </AiScreen>
  );
}
