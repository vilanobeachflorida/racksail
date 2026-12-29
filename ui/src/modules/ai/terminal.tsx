import { Link } from "@tanstack/react-router";
import { type FormEvent, type ReactNode, useId, useState } from "react";
import { useIntl } from "react-intl";
import { useSession, useViewing } from "@/app/identity/session";
import { usePermission } from "@/app/modules";
import { createResource, deleteResource } from "@/app/screens/resources/api";
import { useShell } from "@/app/shell-state";
import { endKeptTerminal } from "@/design/components/terminal/kept";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Checkbox } from "@/design/components/ui/choice";
import { Alert } from "@/design/components/ui/display";
import { Label } from "@/design/components/ui/field";
import { Form } from "@/design/components/ui/form";
import { StatusDot } from "@/design/components/ui/states";
import { useApi } from "@/lib/api/context";
import { codedText } from "@/lib/coded";
import {
  type AssistantTerminal,
  kindNames,
  type TerminalSpec,
  type TerminalStatus,
  useStatus,
  useTyped,
} from "./api";
import { m } from "./ids";
import { keptAs, useTerminalUpdates } from "./own-terminal";
import { AiScreen, Gate, phaseStatus, ScreenHeader, useAiChange } from "./parts";
import { showTerminal } from "./show-terminal";

/** The program assistant terminals run, whose name its vendor gave it. */
const program = "Claude Code";

/** What the program's vendor asks people to accept, by what they use it with. */
const terms = {
  consumer: "https://www.anthropic.com/legal/consumer-terms",
  commercial: "https://www.anthropic.com/legal/commercial-terms",
};

function External({ href, children }: { href: string; children: ReactNode }) {
  return (
    <a
      href={href}
      target="_blank"
      rel="noreferrer noopener"
      className="text-primary underline underline-offset-2"
    >
      {children}
    </a>
  );
}

/** What someone should know before they set their terminal up, and doing so. */
function SetUp({ onSetUp }: { onSetUp: () => void }) {
  const intl = useIntl();
  const id = useId();
  const [accepted, setAccepted] = useState(false);
  const facts = [
    m("ai.terminal.fact.plan"),
    m("ai.terminal.fact.unmodified"),
    m("ai.terminal.fact.sandbox"),
    m("ai.terminal.fact.signIn"),
    m("ai.terminal.fact.size"),
  ];
  return (
    <Card>
      <CardHeader>
        <CardTitle>{intl.formatMessage(m("ai.terminal.setUp.title"), { program })}</CardTitle>
      </CardHeader>
      <CardContent>
        <Form
          onSubmit={(event: FormEvent) => {
            event.preventDefault();
            onSetUp();
          }}
          className="flex flex-col gap-4"
        >
          <ul className="flex list-disc flex-col gap-1.5 ps-5 text-sm">
            {facts.map((fact) => (
              <li key={fact.id}>{intl.formatMessage(fact)}</li>
            ))}
          </ul>
          <div className="flex items-start gap-2">
            <Checkbox
              id={id}
              aria-describedby={`${id}-terms`}
              checked={accepted}
              onCheckedChange={(checked) => setAccepted(checked === true)}
            />
            <div className="flex flex-col gap-1.5">
              <Label htmlFor={id}>{intl.formatMessage(m("ai.terminal.accept"), { program })}</Label>
              <p id={`${id}-terms`} className="text-muted-foreground text-sm">
                {intl.formatMessage(m("ai.terminal.terms"), {
                  consumer: (chunks) => <External href={terms.consumer}>{chunks}</External>,
                  commercial: (chunks) => <External href={terms.commercial}>{chunks}</External>,
                })}
              </p>
            </div>
          </div>
          <Button type="submit" className="self-start" disabled={!accepted}>
            {intl.formatMessage(m("ai.terminal.setUp"))}
          </Button>
        </Form>
      </CardContent>
    </Card>
  );
}

/** The person's terminal: how it is, opening it and removing it. */
function Own({
  terminal,
  ready,
  onOpen,
  onRemove,
}: {
  terminal: AssistantTerminal;
  ready: boolean;
  onOpen: () => void;
  onRemove: (() => void) | null;
}) {
  const intl = useIntl();
  const { status } = terminal;
  const phase = status?.phase;
  const said = status?.message
    ? codedText(intl, {
        message: status.message,
        ...(status.code ? { code: status.code } : {}),
        ...(status.params ? { params: status.params } : {}),
      })
    : "";
  return (
    <Card>
      <CardHeader>
        <CardTitle translate="no">{program}</CardTitle>
      </CardHeader>
      <CardContent className="flex flex-col gap-4">
        <div className="flex flex-wrap items-center gap-x-4 gap-y-1 text-sm">
          <StatusDot
            status={phaseStatus(phase)}
            label={intl.formatMessage(m("ai.terminal.phase"), { phase: phase ?? "pending" })}
          />
          {status?.version ? (
            <span className="text-muted-foreground">
              {intl.formatMessage(m("ai.terminal.version"), { version: status.version })}
            </span>
          ) : null}
        </div>
        {said && (phase === "failed" || phase === "degraded") ? (
          <Alert tone={phase === "failed" ? "danger" : "warning"}>{said}</Alert>
        ) : null}
        <p className="text-muted-foreground text-sm">
          {intl.formatMessage(ready ? m("ai.terminal.signIn") : m("ai.terminal.installingHelp"))}
        </p>
        <div className="flex flex-wrap gap-2">
          <Button onClick={onOpen} disabled={!ready}>
            {intl.formatMessage(m("ai.terminal.open"))}
          </Button>
          {onRemove ? (
            <Button variant="outline" aria-haspopup="dialog" onClick={onRemove}>
              {intl.formatMessage(m("ai.terminal.remove"))}
            </Button>
          ) : null}
        </div>
      </CardContent>
    </Card>
  );
}

function TerminalPage() {
  const intl = useIntl();
  const api = useApi();
  const allowed = usePermission();
  const viewing = useViewing();
  const shell = useShell();
  const { session } = useSession();
  const change = useAiChange();
  const status = useStatus();
  const terminals = useTyped<TerminalSpec, TerminalStatus>(kindNames.terminal);
  const kind = terminals.kind;
  const own = status.data?.terminal;
  useTerminalUpdates(own?.id);
  const mine = terminals.items.find((t) =>
    own ? t.id === own.id : t.spec.user !== undefined && t.spec.user === session?.user.id,
  );
  const others = terminals.items.length - (mine ? 1 : 0);

  const open = () => {
    showTerminal();
    shell.setAssistantOpen(true);
  };
  const setUp = () => {
    if (kind) {
      change.launch({
        title: intl.formatMessage(m("ai.terminal.setUp.title"), { program }),
        send: (options) =>
          createResource(
            api,
            kind,
            { spec: { acceptTerms: true }, scope: { level: "server" } },
            options,
          ),
        onApplied: open,
      });
    }
  };
  const remove = (terminal: AssistantTerminal) => {
    if (kind) {
      change.launch({
        title: intl.formatMessage(m("ai.terminal.removeTitle"), { program }),
        description: intl.formatMessage(m("ai.terminal.removeHelp")),
        send: (options) =>
          deleteResource(api, kind, terminal.id, terminal.resource.revision, options),
        onApplied: () => endKeptTerminal(keptAs(terminal.id)),
      });
    }
  };

  return (
    <Gate
      pending={status.isPending || terminals.pending}
      error={status.error ?? terminals.error}
      failed={intl.formatMessage(m("ai.terminal.loadFailed"))}
      onRetry={() => {
        void status.refetch();
        void terminals.refetch();
      }}
    >
      <div className="mx-auto flex max-w-3xl flex-col gap-6">
        <ScreenHeader
          title={intl.formatMessage(m("ai.terminal.title"))}
          description={intl.formatMessage(m("ai.terminal.description"))}
          back={{ to: "/ai", label: intl.formatMessage(m("ai.overview.title")) }}
        />
        {status.data?.localOnly ? (
          <Alert tone="warning">{intl.formatMessage(m("ai.terminal.localOnly"))}</Alert>
        ) : null}
        {viewing ? (
          <Alert>{intl.formatMessage(m("ai.terminal.viewing"))}</Alert>
        ) : mine ? (
          <Own
            terminal={mine}
            ready={own?.ready ?? false}
            onOpen={open}
            onRemove={allowed("ai.terminal.delete") ? () => remove(mine) : null}
          />
        ) : allowed("ai.terminal.create") ? (
          <SetUp onSetUp={setUp} />
        ) : (
          <Alert>{intl.formatMessage(m("ai.terminal.notAllowed"))}</Alert>
        )}
        {others > 0 ? (
          <p className="text-sm">
            <Link to="/ai/terminals" className="text-primary underline underline-offset-2">
              {intl.formatMessage(m("ai.terminal.others"), { count: others })}
            </Link>
          </p>
        ) : null}
        {change.dialog}
      </div>
    </Gate>
  );
}

export default function AiTerminal() {
  return (
    <AiScreen>
      <TerminalPage />
    </AiScreen>
  );
}
