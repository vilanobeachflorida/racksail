import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { createResource, deleteResource, updateResource } from "@/app/screens/resources/api";
import { Button } from "@/design/components/ui/button";
import { Checkbox, Switch } from "@/design/components/ui/choice";
import { Badge } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input } from "@/design/components/ui/input";
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from "@/design/components/ui/select";
import { words as designWords, useDesignIntl } from "@/design/words";
import { useApi } from "@/lib/api/context";
import {
  type Access,
  type AccessSpec,
  type AccessStatus,
  kindNames,
  type ProviderSpec,
  type ProviderStatus,
  useTyped,
} from "./api";
import { m } from "./ids";
import { AiScreen, formatTokens, Gate, ScreenHeader, Section, useAiChange } from "./parts";

interface Draft {
  account: string;
  providers: string[];
  limitProviders: boolean;
  localOnly: boolean;
  monthlyTokens: string;
  disabled: boolean;
}

/** An account's assistant access from its form: no list of providers allows them all. */
export function accessSpec(draft: Draft): AccessSpec {
  const tokens = Number.parseInt(draft.monthlyTokens, 10);
  return {
    account: draft.account,
    ...(draft.limitProviders ? { providers: draft.providers } : {}),
    ...(draft.localOnly ? { localOnly: true } : {}),
    ...(Number.isFinite(tokens) && tokens >= 0 && draft.monthlyTokens.trim() !== ""
      ? { monthlyTokens: tokens }
      : {}),
    ...(draft.disabled ? { disabled: true } : {}),
  };
}

function AccessForm({
  initial,
  editing,
  accounts,
  providers,
  onSubmit,
  onCancel,
}: {
  initial: Draft;
  editing: boolean;
  accounts: readonly { id: string; name: string }[];
  providers: readonly string[];
  onSubmit: (draft: Draft) => void;
  onCancel: () => void;
}) {
  const intl = useIntl();
  const design = useDesignIntl();
  const [draft, setDraft] = useState(initial);
  const set = <K extends keyof Draft>(k: K, v: Draft[K]) => setDraft((d) => ({ ...d, [k]: v }));
  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (draft.account) {
      onSubmit(draft);
    }
  };
  return (
    <Form className="flex flex-col gap-4 rounded-md border border-border p-4" onSubmit={submit}>
      <Field
        label={intl.formatMessage(m("ai.access.account"))}
        check={draft.account ? undefined : design.formatMessage(designWords.formEnum)}
        required
        requiredLabel={design.formatMessage(designWords.formRequiredMark)}
      >
        <Select value={draft.account} onValueChange={(v) => set("account", v)} disabled={editing}>
          <SelectTrigger>
            <SelectValue placeholder={intl.formatMessage(m("ai.access.chooseAccount"))} />
          </SelectTrigger>
          <SelectContent>
            {accounts.map((a) => (
              <SelectItem key={a.id} value={a.id}>
                {a.name}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
      </Field>
      <div className="flex items-center gap-2">
        <Switch
          id="access-limit"
          checked={draft.limitProviders}
          onCheckedChange={(v) => set("limitProviders", v)}
        />
        <Label htmlFor="access-limit">{intl.formatMessage(m("ai.access.limitProviders"))}</Label>
      </div>
      {draft.limitProviders ? (
        <fieldset className="flex flex-col gap-2 ps-2">
          <legend className="sr-only">{intl.formatMessage(m("ai.access.providers"))}</legend>
          {providers.length === 0 ? (
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("ai.providers.empty"))}
            </p>
          ) : null}
          {providers.map((name) => (
            <div key={name} className="flex items-center gap-2">
              <Checkbox
                id={`access-provider-${name}`}
                checked={draft.providers.includes(name)}
                onCheckedChange={(v) =>
                  set(
                    "providers",
                    v === true
                      ? [...draft.providers, name]
                      : draft.providers.filter((p) => p !== name),
                  )
                }
              />
              <Label htmlFor={`access-provider-${name}`} className="font-mono">
                {name}
              </Label>
            </div>
          ))}
        </fieldset>
      ) : null}
      <div className="flex items-center gap-2">
        <Switch
          id="access-local"
          checked={draft.localOnly}
          onCheckedChange={(v) => set("localOnly", v)}
        />
        <Label htmlFor="access-local">{intl.formatMessage(m("ai.access.localOnly"))}</Label>
      </div>
      <Field
        label={intl.formatMessage(m("ai.access.budget"))}
        description={intl.formatMessage(m("ai.access.budgetHelp"))}
      >
        <Input
          inputMode="numeric"
          value={draft.monthlyTokens}
          onChange={(e) => set("monthlyTokens", e.target.value)}
        />
      </Field>
      <div className="flex items-center gap-2">
        <Switch
          id="access-disabled"
          checked={draft.disabled}
          onCheckedChange={(v) => set("disabled", v)}
        />
        <Label htmlFor="access-disabled">{intl.formatMessage(m("ai.access.disabled"))}</Label>
      </div>
      <div className="flex justify-end gap-2">
        <Button variant="ghost" onClick={onCancel}>
          {intl.formatMessage(m("ai.cancel"))}
        </Button>
        <Button type="submit">{intl.formatMessage(m("ai.access.save"))}</Button>
      </div>
    </Form>
  );
}

const blank: Draft = {
  account: "",
  providers: [],
  limitProviders: false,
  localOnly: false,
  monthlyTokens: "",
  disabled: false,
};

function draftOf(a: Access): Draft {
  return {
    account: a.spec.account,
    providers: a.spec.providers ?? [],
    limitProviders: a.spec.providers !== undefined && a.spec.providers !== null,
    localOnly: a.spec.localOnly ?? false,
    monthlyTokens: a.spec.monthlyTokens !== undefined ? String(a.spec.monthlyTokens) : "",
    disabled: a.spec.disabled ?? false,
  };
}

function AccessRules() {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const change = useAiChange();
  const rules = useTyped<AccessSpec, AccessStatus>(kindNames.access);
  const providers = useTyped<ProviderSpec, ProviderStatus>(kindNames.provider);
  const accounts = useTyped<{ name?: string }, unknown>("core.account");
  const [editing, setEditing] = useState<Access | "new" | null>(null);
  const kind = rules.kind;
  const accountName = (id: string) => accounts.items.find((a) => a.id === id)?.spec.name ?? id;
  const accountList = accounts.items.map((a) => ({ id: a.id, name: a.spec.name ?? a.id }));
  const taken = new Set(rules.items.map((r) => r.spec.account));

  const save = (draft: Draft) => {
    if (!kind) {
      return;
    }
    const spec = accessSpec(draft);
    const current = editing !== "new" ? editing : null;
    change.launch({
      title: intl.formatMessage(m("ai.access.changeTitle"), { account: accountName(spec.account) }),
      send: (options) =>
        current
          ? updateResource(
              api,
              kind,
              current.id,
              { spec, revision: current.resource.revision },
              options,
            )
          : createResource(api, kind, { spec, scope: { level: "server" } }, options),
      onApplied: () => setEditing(null),
    });
  };

  return (
    <Gate
      pending={rules.pending}
      error={rules.error}
      failed={intl.formatMessage(m("ai.access.failed"))}
      onRetry={() => void rules.refetch()}
    >
      <div className="mx-auto flex max-w-4xl flex-col gap-8">
        <ScreenHeader
          title={intl.formatMessage(m("ai.access.title"))}
          description={intl.formatMessage(m("ai.access.description"))}
          back={{ to: "/ai", label: intl.formatMessage(m("ai.overview.title")) }}
          actions={
            allowed("ai.access.create") && editing === null ? (
              <Button aria-expanded={false} onClick={() => setEditing("new")}>
                {intl.formatMessage(m("ai.access.add"))}
              </Button>
            ) : null
          }
        />
        {editing !== null ? (
          <AccessForm
            key={editing === "new" ? "new" : editing.id}
            initial={editing === "new" ? blank : draftOf(editing)}
            editing={editing !== "new"}
            accounts={editing === "new" ? accountList.filter((a) => !taken.has(a.id)) : accountList}
            providers={providers.items.map((p) => p.spec.name)}
            onSubmit={save}
            onCancel={() => setEditing(null)}
          />
        ) : null}
        <Section title={intl.formatMessage(m("ai.access.list"))}>
          {rules.items.length === 0 ? (
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("ai.access.empty"))}
            </p>
          ) : (
            <ul className="flex flex-col divide-y divide-border rounded-md border border-border">
              {rules.items.map((r) => (
                <li key={r.id} className="flex flex-col gap-2 px-3 py-3">
                  <div className="flex flex-wrap items-center gap-2">
                    <span className="font-medium">{accountName(r.spec.account)}</span>
                    {r.spec.disabled ? (
                      <Badge variant="warning">{intl.formatMessage(m("ai.access.off"))}</Badge>
                    ) : null}
                    {r.spec.localOnly ? (
                      <Badge variant="accent">
                        {intl.formatMessage(m("ai.access.localBadge"))}
                      </Badge>
                    ) : null}
                  </div>
                  <p className="text-muted-foreground text-sm">
                    {intl.formatMessage(m("ai.access.summary"), {
                      providers:
                        r.spec.providers === undefined || r.spec.providers === null
                          ? intl.formatMessage(m("ai.access.allProviders"))
                          : r.spec.providers.join(", ") ||
                            intl.formatMessage(m("ai.access.noProviders")),
                      used: formatTokens(intl, r.status?.usedTokens ?? 0),
                      budget:
                        r.spec.monthlyTokens !== undefined
                          ? formatTokens(intl, r.spec.monthlyTokens)
                          : intl.formatMessage(m("ai.access.noLimit")),
                    })}
                  </p>
                  <div className="flex gap-2">
                    {allowed("ai.access.update") ? (
                      <Button size="sm" variant="outline" onClick={() => setEditing(r)}>
                        {intl.formatMessage(m("ai.access.edit"))}
                      </Button>
                    ) : null}
                    {allowed("ai.access.delete") && kind ? (
                      <Button
                        aria-haspopup="dialog"
                        size="sm"
                        variant="ghost"
                        onClick={() =>
                          change.launch({
                            title: intl.formatMessage(m("ai.access.deleteTitle"), {
                              account: accountName(r.spec.account),
                            }),
                            send: (options) =>
                              deleteResource(api, kind, r.id, r.resource.revision, options),
                          })
                        }
                      >
                        {intl.formatMessage(m("ai.access.delete"))}
                      </Button>
                    ) : null}
                  </div>
                </li>
              ))}
            </ul>
          )}
        </Section>
        {change.dialog}
      </div>
    </Gate>
  );
}

export default function AiAccess() {
  return (
    <AiScreen>
      <AccessRules />
    </AiScreen>
  );
}
