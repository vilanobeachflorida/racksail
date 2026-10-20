import { useQuery } from "@tanstack/react-query";
import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { usePermission } from "@/app/modules";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { useChangeFlow } from "@/app/screens/changes/flow";
import { updateResource } from "@/app/screens/resources/api";
import type { Kind, Resource } from "@/app/screens/resources/kinds";
import { useKindLabels } from "@/app/screens/resources/labels";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Textarea } from "@/design/components/ui/input";
import { Skeleton } from "@/design/components/ui/skeleton";
import { useApi } from "@/lib/api/context";
import { containersKey, parseCompose, usePublishing } from "./api";
import {
  CheckField,
  ChoiceField,
  ProblemAlert,
  type RegistryDraft,
  RegistryFields,
  VarsField,
} from "./components";
import { messages as m } from "./messages";
import { compact, type Owner, parseVars, type StackSpec, varLines } from "./model";
import {
  OpeningFields,
  openingsOf,
  stackOpenings,
  stackWeb,
  type WebChoice,
  WebFields,
  webChoicesOf,
  webRefused,
} from "./stack-form";

const policies = ["notify", "manual", "auto"] as const;

/** A stack's settings as the form edits them, beside its compose file. */
interface Draft {
  description: string;
  env: string;
  secretEnv: string;
  dropSecrets: boolean;
  web: Record<string, WebChoice>;
  openings: Record<string, boolean>;
  policy: (typeof policies)[number];
  registry: RegistryDraft;
}

function draftOf(spec: StackSpec): Draft {
  const policy = spec.updates?.policy;
  return {
    description: spec.description ?? "",
    env: varLines(spec.env),
    secretEnv: "",
    dropSecrets: false,
    web: webChoicesOf(spec),
    openings: openingsOf(spec),
    policy: policy === "manual" || policy === "auto" ? policy : "notify",
    registry: {
      server: spec.registry?.server ?? "",
      username: spec.registry?.username ?? "",
      password: "",
    },
  };
}

/**
 * A stack's settings beside its compose file: the variables the file
 * refers to and the secret ones, which web interfaces of its services are
 * published and how, which of its ports the firewall opens, and when its
 * images are checked. The file itself changes on the Compose file tab.
 * The change is made from the revision the form started from and goes
 * through its preview.
 */
export function StackSettings({
  kind,
  resource,
  onDone,
}: {
  kind: Kind;
  resource: Resource;
  /** What happens once the change applied, or the edits are dropped. */
  onDone: () => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const labels = useKindLabels();
  const spec = resource.spec as StackSpec;
  const owner: Owner =
    resource.scope.level === "server"
      ? { level: "server" }
      : { level: "account", id: resource.scope.id ?? "" };
  const [draft, setDraft] = useState<Draft>(() => draftOf(spec));
  const [revision, setRevision] = useState(resource.revision);
  const [error, setError] = useState<unknown>(null);
  const [open, setOpen] = useState(false);
  const [tried, setTried] = useState(false);
  const publishing = usePublishing(owner);
  const flow = useChangeFlow({ onApplied: onDone });
  const vars = parseVars(draft.env);
  const secrets = parseVars(draft.secretEnv);
  const secretNames = Object.keys(secrets.values).sort();
  const kept = spec.secretEnv ? (spec.secretEnvNames ?? []) : [];
  // What the stack's file runs, read with the variables as they would be,
  // so the web interfaces and ports offered are those the file publishes.
  const names = secretNames.length > 0 || draft.dropSecrets ? secretNames : kept;
  const summary = useQuery({
    queryKey: [...containersKey, "compose", resource.id, spec.compose, vars.values, names],
    queryFn: () =>
      parseCompose(api, { compose: spec.compose, env: vars.values, secretNames: names, owner }),
    enabled: vars.bad.length === 0,
  });
  const moved = revision !== resource.revision;
  const may = allowed(`${kind.name}.update`) && !resource.deletedAt;
  const set = (patch: Partial<Draft>) => setDraft((d) => ({ ...d, ...patch }));
  const refused = webRefused(draft.web, publishing.data);
  const registryBad = draft.registry.server.trim() !== "" && draft.registry.username.trim() === "";

  const restart = () => {
    setDraft(draftOf(resource.spec as StackSpec));
    setRevision(resource.revision);
    setError(null);
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setTried(true);
    setError(null);
    if (vars.bad.length > 0 || secrets.bad.length > 0 || registryBad || refused || !summary.data) {
      return;
    }
    const next: StackSpec = {
      ...spec,
      env: vars.values,
      web: stackWeb(summary.data, draft.web, spec.web),
      openings:
        owner.level === "server" ? stackOpenings(summary.data, draft.openings, spec.openings) : [],
      updates: { ...(spec.updates ?? {}), policy: draft.policy },
    };
    if (draft.description.trim()) {
      next.description = draft.description.trim();
    } else {
      delete next.description;
    }
    // The password saved stays with its registry until another is typed.
    const server = draft.registry.server.trim();
    if (server) {
      const password = spec.registry?.server === server ? spec.registry.password : undefined;
      next.registry = {
        server,
        username: draft.registry.username.trim(),
        ...(password ? { password } : {}),
      };
    } else {
      delete next.registry;
    }
    const values: Record<string, string> = {
      ...(secretNames.length > 0 ? { secretEnv: draft.secretEnv } : {}),
      ...(server && draft.registry.password !== ""
        ? { "registry.password": draft.registry.password }
        : {}),
    };
    const carriesSecrets = Object.keys(values).length > 0;
    if (secretNames.length > 0) {
      // The values go with the change; the pipeline keeps them as a new
      // secret and puts its reference in the settings.
      delete next.secretEnv;
      next.secretEnvNames = secretNames;
    } else if (draft.dropSecrets) {
      delete next.secretEnv;
      delete next.secretEnvNames;
    }
    setOpen(true);
    try {
      await flow.preview({
        carriesSecrets,
        send: (options) =>
          updateResource(
            api,
            kind,
            resource.id,
            {
              spec: compact(next),
              revision,
              ...(carriesSecrets ? { secrets: values } : {}),
            },
            options,
          ),
      });
    } catch (err) {
      setOpen(false);
      flow.reset();
      setError(err);
    }
  };

  if (!may) {
    return <Alert tone="info">{intl.formatMessage(m.settingsReadOnly)}</Alert>;
  }
  return (
    <form className="flex max-w-3xl flex-col gap-6" onSubmit={(e) => void submit(e)} noValidate>
      <p className="text-muted-foreground text-sm">{intl.formatMessage(m.stackSettingsHelp)}</p>
      {moved ? (
        <Alert
          tone="warning"
          actions={
            <Button type="button" variant="outline" size="sm" onClick={restart}>
              {intl.formatMessage(m.editRestart)}
            </Button>
          }
        >
          {intl.formatMessage(m.editMoved)}
        </Alert>
      ) : null}
      {error ? <ProblemAlert error={error} /> : null}
      <Field label={intl.formatMessage(m.formDescription)}>
        <Textarea
          value={draft.description}
          onChange={(e) => set({ description: e.target.value })}
          maxLength={500}
          rows={2}
        />
      </Field>
      <div className="flex flex-col gap-4">
        <VarsField
          label={intl.formatMessage(m.composeVars)}
          description={intl.formatMessage(m.composeVarsHelp)}
          value={draft.env}
          onChange={(env) => set({ env })}
        />
        <VarsField
          label={intl.formatMessage(m.secretEnv)}
          description={
            kept.length > 0
              ? intl.formatMessage(m.secretEnvKept, {
                  names: intl.formatList(kept, { type: "conjunction" }),
                })
              : intl.formatMessage(m.composeSecretVarsHelp)
          }
          value={draft.secretEnv}
          onChange={(secretEnv) => set({ secretEnv })}
          secret
        />
        {kept.length > 0 && draft.secretEnv.trim() === "" ? (
          <CheckField
            checked={draft.dropSecrets}
            onChange={(dropSecrets) => set({ dropSecrets })}
            label={intl.formatMessage(m.secretEnvRemove)}
          />
        ) : null}
      </div>
      <RegistryFields
        value={draft.registry}
        onChange={(registry) => set({ registry })}
        kept={Boolean(
          spec.registry?.password && spec.registry.server === draft.registry.server.trim(),
        )}
        bad={tried && registryBad}
      />
      {summary.isPending && vars.bad.length === 0 ? (
        <Skeleton className="h-24 w-full" />
      ) : summary.isError ? (
        <ProblemAlert error={summary.error} />
      ) : summary.data ? (
        <>
          <WebFields
            summary={summary.data}
            web={draft.web}
            onChange={(web) => set({ web })}
            publishing={publishing.data}
          />
          {owner.level === "server" ? (
            <OpeningFields
              summary={summary.data}
              openings={draft.openings}
              onChange={(openings) => set({ openings })}
            />
          ) : null}
        </>
      ) : null}
      <ChoiceField
        label={intl.formatMessage(m.policy)}
        value={draft.policy}
        values={policies}
        onChange={(policy) => set({ policy })}
        name={(p) => intl.formatMessage(m.policyName, { policy: p })}
      />
      {tried && !summary.data && !summary.isError ? (
        <p className="text-danger text-sm" role="alert">
          {intl.formatMessage(m.composeCheckFirst)}
        </p>
      ) : null}
      <div className="flex flex-wrap gap-2">
        <Button type="submit" disabled={flow.state.step === "previewing"}>
          {intl.formatMessage(m.review)}
        </Button>
        <Button
          type="button"
          variant="outline"
          onClick={() => {
            restart();
            onDone();
          }}
        >
          {intl.formatMessage(m.cancel)}
        </Button>
      </div>
      <ChangeDialog
        open={open}
        onOpenChange={setOpen}
        title={intl.formatMessage(m.reviewStackChange, { name: spec.name })}
        flow={flow}
        kindLabel={labels.kind}
        resourceName={labels.resourceName}
      />
    </form>
  );
}
