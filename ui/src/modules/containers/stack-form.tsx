import { useNavigate } from "@tanstack/react-router";
import { type FormEvent, lazy, Suspense, useEffect, useState } from "react";
import { useIntl } from "react-intl";
import { useChangeFlow } from "@/app/screens/changes/flow";
import { createResource } from "@/app/screens/resources/api";
import { type Kind, resourcePath } from "@/app/screens/resources/kinds";
import { CodeEditor } from "@/design/components/code-editor";
import { Button } from "@/design/components/ui/button";
import { Field } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { Input, Textarea } from "@/design/components/ui/input";
import { Skeleton } from "@/design/components/ui/skeleton";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import { whenIdle } from "@/lib/idle";
import { parseCompose } from "./api";
import {
  ProblemAlert,
  type RegistryDraft,
  RegistryFields,
  ReviewDialog,
  VarsField,
} from "./components";
import { messages as m } from "./messages";
import {
  badOpenings,
  type ComposeSummary,
  composeRisks,
  type OpeningChoice,
  type Owner,
  parseVars,
  type Risk,
  type StackSpec,
  scopeOf,
  stackOpenings,
  stackWeb,
  validName,
  type WebChoice,
} from "./model";
import {
  ComposeSummaryView,
  OpeningFields,
  preloadReadParts,
  RiskWarnings,
  WebFields,
} from "./read-parts";

const policies = ["notify", "manual", "auto"] as const;
type Policy = (typeof policies)[number];

// The update policy's select loads beside the form rather than before it,
// so the form and its editor show as soon as their own code is here.
const ChoiceField = lazy(() => import("./select-fields").then((f) => ({ default: f.ChoiceField })));

/** What the panel found in a compose file, and the file it read. */
interface Checked {
  of: string;
  summary: ComposeSummary;
}

/**
 * A compose stack to add: its name, the compose file in an editor, the
 * variables the file refers to, and once the panel has read the file, the
 * web interfaces to publish, the ports to open and the warnings to accept.
 */
export function StackForm({
  kind,
  owner,
  onCancel,
}: {
  kind: Kind;
  owner: Owner;
  onCancel: () => void;
}) {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [compose, setCompose] = useState("");
  const [env, setEnv] = useState("");
  const [secretEnv, setSecretEnv] = useState("");
  const [registry, setRegistry] = useState<RegistryDraft>({
    server: "",
    username: "",
    password: "",
  });
  const [policy, setPolicy] = useState<Policy>("notify");
  const [checked, setChecked] = useState<Checked | null>(null);
  const [checking, setChecking] = useState(false);
  const [checkError, setCheckError] = useState<unknown>(null);
  const [web, setWeb] = useState<Record<string, WebChoice>>({});
  const [openings, setOpenings] = useState<Record<string, OpeningChoice>>({});
  const [accepted, setAccepted] = useState<Risk[]>([]);
  const [tried, setTried] = useState(false);
  const [error, setError] = useState<unknown>(null);
  const [open, setOpen] = useState(false);
  const flow = useChangeFlow({
    onApplied: (cs: ChangeSet) => {
      const id = cs.changes?.[0]?.id;
      if (id) {
        void navigate({ to: resourcePath(kind, id) });
      }
    },
  });
  const vars = parseVars(env);
  const secrets = parseVars(secretEnv);
  const registryBad = registry.server.trim() !== "" && registry.username.trim() === "";
  const secretNames = Object.keys(secrets.values).sort();
  // What the panel read is only good for the file and variables it read.
  const of = JSON.stringify([compose, vars.values, secretNames, owner]);
  const summary = checked?.of === of ? checked.summary : null;
  const needed = summary ? composeRisks(summary) : [];

  useEffect(() => whenIdle(preloadReadParts), []);

  const check = async (): Promise<ComposeSummary | null> => {
    preloadReadParts();
    setChecking(true);
    setCheckError(null);
    try {
      const read = await parseCompose(api, {
        compose,
        env: vars.values,
        secretNames,
        owner,
      });
      setChecked({ of, summary: read });
      return read;
    } catch (err) {
      setCheckError(err);
      return null;
    } finally {
      setChecking(false);
    }
  };

  const submit = async (e: FormEvent) => {
    e.preventDefault();
    setTried(true);
    setError(null);
    if (
      !validName(name.trim()) ||
      compose.trim() === "" ||
      vars.bad.length > 0 ||
      secrets.bad.length > 0 ||
      registryBad
    ) {
      return;
    }
    const read = summary ?? (await check());
    if (!read || badOpenings(read, openings).length > 0) {
      return;
    }
    const risks = composeRisks(read);
    if (risks.some((r) => !accepted.includes(r))) {
      return;
    }
    const spec: StackSpec = {
      name: name.trim(),
      ...(description.trim() ? { description: description.trim() } : {}),
      compose,
      env: vars.values,
      ...(secretNames.length > 0 ? { secretEnvNames: secretNames } : {}),
      web: stackWeb(read, web),
      openings: stackOpenings(read, openings),
      updates: { policy },
      ...(risks.length > 0 ? { acceptRisks: risks } : {}),
      ...(registry.server.trim()
        ? { registry: { server: registry.server.trim(), username: registry.username.trim() } }
        : {}),
    };
    const values: Record<string, string> = {
      ...(secretNames.length > 0 ? { secretEnv } : {}),
      ...(registry.server.trim() && registry.password !== ""
        ? { "registry.password": registry.password }
        : {}),
    };
    const carriesSecrets = Object.keys(values).length > 0;
    setOpen(true);
    try {
      await flow.preview({
        carriesSecrets,
        send: (options) =>
          createResource(
            api,
            kind,
            {
              spec,
              scope: scopeOf(owner),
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

  const nameProblem =
    tried && name.trim() === ""
      ? intl.formatMessage(m.nameMissing)
      : name.trim() !== "" && !validName(name.trim())
        ? intl.formatMessage(m.nameInvalid)
        : undefined;
  return (
    <Form className="flex flex-col gap-6" onSubmit={(e) => void submit(e)}>
      {error ? <ProblemAlert error={error} /> : null}
      <Field
        label={intl.formatMessage(m.formName)}
        description={intl.formatMessage(m.stackNameHelp)}
        required
        requiredLabel={intl.formatMessage(m.required)}
        error={nameProblem}
      >
        <Input
          value={name}
          onChange={(e) => setName(e.target.value)}
          spellCheck={false}
          autoComplete="off"
          translate="no"
          className="max-w-md font-mono"
          maxLength={40}
        />
      </Field>
      <Field label={intl.formatMessage(m.formDescription)}>
        <Textarea
          value={description}
          onChange={(e) => setDescription(e.target.value)}
          maxLength={500}
          rows={2}
        />
      </Field>
      <div className="flex flex-col gap-1.5">
        <p className="font-medium text-sm">{intl.formatMessage(m.composeFile)}</p>
        <p className="text-muted-foreground text-xs">{intl.formatMessage(m.composeFileHelp)}</p>
        <CodeEditor
          value={compose}
          onChange={setCompose}
          language="yaml"
          label={intl.formatMessage(m.composeFile)}
          placeholder={"services:\n  web:\n    image: nginx:1.27\n    ports:\n      - 8080:80"}
          height="18rem"
        />
        {tried && compose.trim() === "" ? (
          <p className="text-danger text-xs" role="alert">
            {intl.formatMessage(m.composeMissing)}
          </p>
        ) : null}
      </div>
      <div className="flex flex-col gap-4">
        <VarsField
          label={intl.formatMessage(m.composeVars)}
          description={intl.formatMessage(m.composeVarsHelp)}
          value={env}
          onChange={setEnv}
          tried={tried}
        />
        <VarsField
          label={intl.formatMessage(m.secretEnv)}
          description={intl.formatMessage(m.composeSecretVarsHelp)}
          value={secretEnv}
          onChange={setSecretEnv}
          tried={tried}
          secret
        />
      </div>
      <RegistryFields
        value={registry}
        onChange={setRegistry}
        kept={false}
        bad={tried && registryBad}
      />
      <div className="flex flex-col gap-3">
        <Button
          type="button"
          variant="outline"
          className="self-start"
          disabled={checking || compose.trim() === ""}
          onClick={() => void check()}
        >
          {intl.formatMessage(checking ? m.composeChecking : m.composeCheck)}
        </Button>
        {checkError ? <ProblemAlert error={checkError} /> : null}
        {summary ? (
          <Suspense fallback={<Skeleton className="h-24 w-full" />}>
            <ComposeSummaryView summary={summary} />
          </Suspense>
        ) : tried && !checkError ? (
          <p className="text-muted-foreground text-sm">{intl.formatMessage(m.composeCheckFirst)}</p>
        ) : null}
      </div>
      {summary ? (
        <Suspense fallback={<Skeleton className="h-32 w-full" />}>
          <WebFields summary={summary} web={web} onChange={setWeb} />
          <OpeningFields
            summary={summary}
            openings={openings}
            onChange={setOpenings}
            account={owner.level === "account"}
            bad={tried ? badOpenings(summary, openings) : []}
          />
        </Suspense>
      ) : null}
      <Suspense fallback={<Skeleton className="h-16 w-full max-w-md" />}>
        <ChoiceField
          label={intl.formatMessage(m.policy)}
          value={policy}
          values={policies}
          onChange={(p) => setPolicy(p as Policy)}
          name={(p) => intl.formatMessage(m.policyName, { policy: p })}
        />
      </Suspense>
      {needed.length > 0 ? (
        <Suspense fallback={<Skeleton className="h-24 w-full" />}>
          <RiskWarnings needed={needed} accepted={accepted} onChange={setAccepted} />
        </Suspense>
      ) : null}
      {tried && needed.some((r) => !accepted.includes(r)) ? (
        <p className="text-danger text-sm" role="alert">
          {intl.formatMessage(m.riskNeeded)}
        </p>
      ) : null}
      <div className="flex flex-wrap gap-2">
        <Button type="submit" disabled={checking || flow.state.step === "previewing"}>
          {intl.formatMessage(m.review)}
        </Button>
        <Button type="button" variant="outline" onClick={onCancel}>
          {intl.formatMessage(m.cancel)}
        </Button>
      </div>
      <ReviewDialog
        open={open}
        onOpenChange={setOpen}
        title={intl.formatMessage(m.reviewStack, { name: name.trim() })}
        flow={flow}
      />
    </Form>
  );
}
