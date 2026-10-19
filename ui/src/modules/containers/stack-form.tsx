import { useNavigate } from "@tanstack/react-router";
import { type FormEvent, useState } from "react";
import { useIntl } from "react-intl";
import { ChangeDialog } from "@/app/screens/changes/dialog";
import { useChangeFlow } from "@/app/screens/changes/flow";
import { createResource } from "@/app/screens/resources/api";
import { type Kind, resourcePath } from "@/app/screens/resources/kinds";
import { useKindLabels } from "@/app/screens/resources/labels";
import { CodeEditor } from "@/design/components/code-editor";
import { Button } from "@/design/components/ui/button";
import { Alert } from "@/design/components/ui/display";
import { Field } from "@/design/components/ui/field";
import { Input, Textarea } from "@/design/components/ui/input";
import {
  Table,
  TableBody,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
} from "@/design/components/ui/table";
import { useApi } from "@/lib/api/context";
import type { ChangeSet } from "@/lib/changes";
import { parseCompose } from "./api";
import { AccessChoice } from "./app-form";
import { CheckField, ChoiceField, ProblemAlert, RiskWarnings, VarsField } from "./components";
import { messages as m } from "./messages";
import {
  type ComposeSummary,
  composeRisks,
  type Owner,
  parseVars,
  publishedPorts,
  type Risk,
  type StackSpec,
  scopeOf,
  validName,
  webChoices,
} from "./model";

const policies = ["notify", "manual", "auto"] as const;

/** What the panel found in a compose file, and the file it read. */
interface Checked {
  of: string;
  summary: ComposeSummary;
}

/** A published web interface of a stack's service, as the form edits it. */
interface WebChoice {
  publish: boolean;
  host: string;
  access: "public" | "panel";
}

/** The services a compose file runs, as the panel read it. */
export function ComposeSummaryView({ summary }: { summary: ComposeSummary }) {
  const intl = useIntl();
  return (
    <div className="flex flex-col gap-3">
      <h3 className="font-medium text-sm">{intl.formatMessage(m.composeServices)}</h3>
      <Table aria-label={intl.formatMessage(m.composeServices)}>
        <TableHeader>
          <TableRow>
            <TableHead>{intl.formatMessage(m.colService)}</TableHead>
            <TableHead>{intl.formatMessage(m.colImage)}</TableHead>
            <TableHead>{intl.formatMessage(m.colPorts)}</TableHead>
            <TableHead>{intl.formatMessage(m.colMounts)}</TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {(summary.services ?? []).map((s) => (
            <TableRow key={s.name}>
              <TableCell className="font-medium" translate="no">
                {s.name}
              </TableCell>
              <TableCell className="font-mono text-xs" translate="no">
                {s.image}
              </TableCell>
              <TableCell className="font-mono text-xs" translate="no">
                {(s.ports ?? []).join(", ")}
              </TableCell>
              <TableCell className="font-mono text-xs" translate="no">
                {(s.mounts ?? []).join(", ")}
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
      {summary.warnings?.length ? (
        <Alert tone="info" title={intl.formatMessage(m.composeWarnings)}>
          <ul className="list-disc ps-5">
            {summary.warnings.map((w) => (
              <li key={w}>{w}</li>
            ))}
          </ul>
        </Alert>
      ) : null}
    </div>
  );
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
  const labels = useKindLabels();
  const [name, setName] = useState("");
  const [description, setDescription] = useState("");
  const [compose, setCompose] = useState("");
  const [env, setEnv] = useState("");
  const [secretEnv, setSecretEnv] = useState("");
  const [policy, setPolicy] = useState<(typeof policies)[number]>("notify");
  const [checked, setChecked] = useState<Checked | null>(null);
  const [checking, setChecking] = useState(false);
  const [checkError, setCheckError] = useState<unknown>(null);
  const [web, setWeb] = useState<Record<string, WebChoice>>({});
  const [openings, setOpenings] = useState<Record<string, boolean>>({});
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
  const secretNames = Object.keys(secrets.values).sort();
  // What the panel read is only good for the file and variables it read.
  const of = JSON.stringify([compose, vars.values, secretNames, owner]);
  const summary = checked?.of === of ? checked.summary : null;
  const needed = summary ? composeRisks(summary) : [];

  const check = async (): Promise<ComposeSummary | null> => {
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
      secrets.bad.length > 0
    ) {
      return;
    }
    const read = summary ?? (await check());
    if (!read) {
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
      web: webChoices(read).flatMap(({ service, port }) => {
        const choice = web[`${service}:${port}`];
        return choice?.publish
          ? [
              {
                service,
                port,
                publish: true,
                access: choice.access,
                ...(choice.host.trim() ? { host: choice.host.trim() } : {}),
              },
            ]
          : [];
      }),
      openings: publishedPorts(read)
        .filter((p) => openings[`${p.port}/${p.protocol}`])
        .map((p) => ({ port: p.port, protocol: p.protocol === "udp" ? "udp" : "tcp" })),
      updates: { policy },
      ...(risks.length > 0 ? { acceptRisks: risks } : {}),
    };
    setOpen(true);
    try {
      await flow.preview({
        carriesSecrets: secretNames.length > 0,
        send: (options) =>
          createResource(
            api,
            kind,
            {
              spec,
              scope: scopeOf(owner),
              ...(secretNames.length > 0 ? { secrets: { secretEnv } } : {}),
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
    <form className="flex flex-col gap-6" onSubmit={(e) => void submit(e)} noValidate>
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
        />
        <VarsField
          label={intl.formatMessage(m.secretEnv)}
          description={intl.formatMessage(m.composeSecretVarsHelp)}
          value={secretEnv}
          onChange={setSecretEnv}
          secret
        />
      </div>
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
          <ComposeSummaryView summary={summary} />
        ) : tried && !checkError ? (
          <p className="text-muted-foreground text-sm">{intl.formatMessage(m.composeCheckFirst)}</p>
        ) : null}
      </div>
      {summary && webChoices(summary).length > 0 ? (
        <fieldset className="flex flex-col gap-3">
          <legend className="font-medium text-sm">{intl.formatMessage(m.composeWeb)}</legend>
          <p className="-mt-2 text-muted-foreground text-xs">
            {intl.formatMessage(m.composeWebHelp)}
          </p>
          {webChoices(summary).map(({ service, port }) => {
            const key = `${service}:${port}`;
            const choice = web[key] ?? { publish: false, host: "", access: "panel" as const };
            const update = (patch: Partial<WebChoice>) =>
              setWeb((w) => ({ ...w, [key]: { ...choice, ...patch } }));
            return (
              <div key={key} className="flex flex-col gap-3">
                <CheckField
                  checked={choice.publish}
                  onChange={(publish) => update({ publish })}
                  label={intl.formatMessage(m.composeWebService, { service, port })}
                />
                {choice.publish ? (
                  <div className="flex flex-col gap-3 ps-6">
                    <Field
                      label={intl.formatMessage(m.host)}
                      description={intl.formatMessage(m.hostHelp)}
                    >
                      <Input
                        value={choice.host}
                        onChange={(e) => update({ host: e.target.value })}
                        spellCheck={false}
                        translate="no"
                        className="max-w-md"
                      />
                    </Field>
                    <AccessChoice value={choice.access} onChange={(access) => update({ access })} />
                  </div>
                ) : null}
              </div>
            );
          })}
        </fieldset>
      ) : null}
      {summary && owner.level === "server" && publishedPorts(summary).length > 0 ? (
        <fieldset className="flex flex-col gap-2">
          <legend className="font-medium text-sm">{intl.formatMessage(m.composeOpenings)}</legend>
          {publishedPorts(summary).map((p) => {
            const key = `${p.port}/${p.protocol}`;
            return (
              <CheckField
                key={key}
                checked={Boolean(openings[key])}
                onChange={(on) => setOpenings((o) => ({ ...o, [key]: on }))}
                label={intl.formatMessage(m.composeOpenPort, p)}
              />
            );
          })}
        </fieldset>
      ) : null}
      <ChoiceField
        label={intl.formatMessage(m.policy)}
        value={policy}
        values={policies}
        onChange={setPolicy}
        name={(p) => intl.formatMessage(m.policyName, { policy: p })}
      />
      <RiskWarnings needed={needed} accepted={accepted} onChange={setAccepted} />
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
      <ChangeDialog
        open={open}
        onOpenChange={setOpen}
        title={intl.formatMessage(m.reviewStack, { name: name.trim() })}
        flow={flow}
        kindLabel={labels.kind}
        resourceName={labels.resourceName}
      />
    </form>
  );
}
