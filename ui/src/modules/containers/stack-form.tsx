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
import {
  CheckField,
  ChoiceField,
  ProblemAlert,
  type RegistryDraft,
  RegistryFields,
  RiskWarnings,
  VarsField,
  WarningList,
} from "./components";
import { messages as m } from "./messages";
import {
  type ComposeSummary,
  composeRisks,
  maxNetworks,
  networksText,
  type Owner,
  parseNetworks,
  parseVars,
  portLabel,
  publishedPorts,
  type Risk,
  type StackOpening,
  type StackSpec,
  scopeOf,
  validName,
  webChoices,
} from "./model";
import { AccessChoice } from "./publishing";

const policies = ["notify", "manual", "auto"] as const;

/** What the panel found in a compose file, and the file it read. */
interface Checked {
  of: string;
  summary: ComposeSummary;
}

/** A published web interface of a stack's service, as the form edits it. */
export interface WebChoice {
  publish: boolean;
  host: string;
  access: "public" | "panel";
}

/** The web interfaces a stack publishes, as the form edits them, by service:port. */
export function webChoicesOf(spec: StackSpec): Record<string, WebChoice> {
  const out: Record<string, WebChoice> = {};
  for (const w of spec.web ?? []) {
    out[`${w.service}:${w.port}`] = {
      publish: Boolean(w.publish),
      host: w.host ?? "",
      access: w.access === "public" ? "public" : "panel",
    };
  }
  return out;
}

/** A port of a stack as the form edits it: whether the firewall opens it, and to whom. */
export interface OpeningChoice {
  open: boolean;
  /** The networks it lets in, as typed; everyone when empty. */
  from: string;
}

/** The ports a stack opens in the firewall, as the form edits them, by port/protocol. */
export function openingsOf(spec: StackSpec): Record<string, OpeningChoice> {
  return Object.fromEntries(
    (spec.openings ?? []).map((o) => [
      `${o.port}/${o.protocol ?? "tcp"}`,
      { open: true, from: networksText(o.from) },
    ]),
  );
}

/**
 * The ports the compose file publishes, by port/protocol, that are open
 * to networks that aren't all networks.
 */
export function badOpenings(
  summary: ComposeSummary,
  openings: Readonly<Record<string, OpeningChoice>>,
): string[] {
  return publishedPorts(summary).flatMap((p) => {
    const key = `${p.port}/${p.protocol}`;
    const choice = openings[key];
    return choice?.open && parseNetworks(choice.from).bad ? [key] : [];
  });
}

/**
 * The web interfaces to publish, from what the compose file publishes,
 * keeping what the stack had for each service and port: its host name and
 * the local port the edge reaches it at.
 */
export function stackWeb(
  summary: ComposeSummary,
  web: Readonly<Record<string, WebChoice>>,
  before: StackSpec["web"] = [],
): NonNullable<StackSpec["web"]> {
  return webChoices(summary).flatMap(({ service, port }) => {
    const choice = web[`${service}:${port}`];
    if (!choice?.publish) {
      return [];
    }
    const old = (before ?? []).find((w) => w.service === service && w.port === port);
    const host = choice.host.trim();
    const out = {
      ...(old ?? {}),
      service,
      port,
      publish: true,
      access: choice.access,
      ...(host ? { host } : {}),
    };
    if (!host) {
      delete out.host;
    }
    return [out];
  });
}

/**
 * The ports to open in the firewall, from what the compose file
 * publishes, each with the networks it lets in.
 */
export function stackOpenings(
  summary: ComposeSummary,
  openings: Readonly<Record<string, OpeningChoice>>,
  before: StackSpec["openings"] = [],
): NonNullable<StackSpec["openings"]> {
  return publishedPorts(summary).flatMap((p) => {
    const choice = openings[`${p.port}/${p.protocol}`];
    if (!choice?.open) {
      return [];
    }
    const protocol = p.protocol === "udp" ? "udp" : "tcp";
    const old = (before ?? []).find((o) => o.port === p.port && (o.protocol ?? "tcp") === protocol);
    const out: StackOpening = { ...(old ?? {}), port: p.port, protocol };
    const from = parseNetworks(choice.from).values;
    if (from.length > 0) {
      out.from = from;
    } else {
      delete out.from;
    }
    return [out];
  });
}

/** Which of a compose file's web interfaces to publish, and how. */
export function WebFields({
  summary,
  web,
  onChange,
}: {
  summary: ComposeSummary;
  web: Readonly<Record<string, WebChoice>>;
  onChange: (web: Record<string, WebChoice>) => void;
}) {
  const intl = useIntl();
  const choices = webChoices(summary);
  if (choices.length === 0) {
    return null;
  }
  return (
    <fieldset className="flex flex-col gap-3">
      <legend className="mb-1 font-medium text-sm">{intl.formatMessage(m.composeWeb)}</legend>
      <p className="text-muted-foreground text-xs">{intl.formatMessage(m.composeWebHelp)}</p>
      {choices.map(({ service, port }) => {
        const key = `${service}:${port}`;
        const choice = web[key] ?? { publish: false, host: "", access: "panel" as const };
        const update = (patch: Partial<WebChoice>) =>
          onChange({ ...web, [key]: { ...choice, ...patch } });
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
  );
}

/**
 * Which of the ports a compose file publishes the firewall lets others
 * reach, and who: everyone, or the networks named. bad lists the ports,
 * by port/protocol, whose networks to mark.
 */
export function OpeningFields({
  summary,
  openings,
  onChange,
  account,
  bad = [],
}: {
  summary: ComposeSummary;
  openings: Readonly<Record<string, OpeningChoice>>;
  onChange: (openings: Record<string, OpeningChoice>) => void;
  /** Whether the stack is an account's, whose ports open on the account's addresses. */
  account: boolean;
  bad?: readonly string[];
}) {
  const intl = useIntl();
  const ports = publishedPorts(summary);
  if (ports.length === 0) {
    return null;
  }
  return (
    <fieldset className="flex flex-col gap-3">
      <legend className="mb-1 font-medium text-sm">{intl.formatMessage(m.composeOpenings)}</legend>
      <p className="text-muted-foreground text-xs">
        {intl.formatMessage(m.composeOpeningsHelp)}
        {account ? ` ${intl.formatMessage(m.composeOpeningsAccount)}` : null}
      </p>
      {ports.map((p) => {
        const key = `${p.port}/${p.protocol}`;
        const choice = openings[key] ?? { open: false, from: "" };
        const update = (patch: Partial<OpeningChoice>) =>
          onChange({ ...openings, [key]: { ...choice, ...patch } });
        return (
          <div key={key} className="flex flex-col gap-2">
            <CheckField
              checked={choice.open}
              onChange={(open) => update({ open })}
              label={intl.formatMessage(m.composeOpenPort, p)}
            />
            {choice.open ? (
              <Input
                value={choice.from}
                onChange={(e) => update({ from: e.target.value })}
                className="ms-6 max-w-md font-mono"
                spellCheck={false}
                autoComplete="off"
                translate="no"
                placeholder={intl.formatMessage(m.portFromEveryone)}
                aria-label={intl.formatMessage(m.composeOpenFrom, p)}
                {...(bad.includes(key) ? { "aria-invalid": true } : {})}
              />
            ) : null}
          </div>
        );
      })}
      {bad.length > 0 ? (
        <p className="text-danger text-xs" role="alert">
          {intl.formatMessage(m.composeOpenFromBad, { max: maxNetworks })}
        </p>
      ) : null}
    </fieldset>
  );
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
                {(s.ports ?? []).map(portLabel).join(", ")}
              </TableCell>
              <TableCell className="font-mono text-xs" translate="no">
                {(s.mounts ?? []).join(", ")}
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
      <WarningList title={intl.formatMessage(m.composeWarnings)} warnings={summary.warnings} />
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
  const [registry, setRegistry] = useState<RegistryDraft>({
    server: "",
    username: "",
    password: "",
  });
  const [policy, setPolicy] = useState<(typeof policies)[number]>("notify");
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
          <ComposeSummaryView summary={summary} />
        ) : tried && !checkError ? (
          <p className="text-muted-foreground text-sm">{intl.formatMessage(m.composeCheckFirst)}</p>
        ) : null}
      </div>
      {summary ? <WebFields summary={summary} web={web} onChange={setWeb} /> : null}
      {summary ? (
        <OpeningFields
          summary={summary}
          openings={openings}
          onChange={setOpenings}
          account={owner.level === "account"}
          bad={tried ? badOpenings(summary, openings) : []}
        />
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
