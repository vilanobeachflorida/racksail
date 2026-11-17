import { useNavigate } from "@tanstack/react-router";
import { KeyRound } from "lucide-react";
import { type FormEvent, useId, useState } from "react";
import { useIntl } from "react-intl";
import { createResource } from "@/app/screens/resources/api";
import type { Kind } from "@/app/screens/resources/kinds";
import { Button } from "@/design/components/ui/button";
import { Card, CardContent, CardHeader, CardTitle } from "@/design/components/ui/card";
import { Checkbox, RadioGroup, RadioGroupItem } from "@/design/components/ui/choice";
import { Alert } from "@/design/components/ui/display";
import { Field, Label } from "@/design/components/ui/field";
import { Input, Textarea } from "@/design/components/ui/input";
import { useApi } from "@/lib/api/context";
import { errorMessage } from "@/lib/errors";
import {
  type HostKey,
  lookUpHostKeys,
  type MigrationSpec,
  migrationPath,
  useSources,
} from "../api";
import { useChange } from "../change";
import { m } from "../m";
import { MigrationScreen, useSourceText } from "../shared";

function NewMigration({ kind }: { kind: Kind }) {
  const intl = useIntl();
  const api = useApi();
  const navigate = useNavigate();
  const change = useChange();
  const sources = useSources();
  const sourceText = useSourceText();
  const ids = useId();
  const [source, setSource] = useState("cwp");
  const [name, setName] = useState("");
  const [host, setHost] = useState("");
  const [port, setPort] = useState("");
  const [user, setUser] = useState("root");
  const [auth, setAuth] = useState<"password" | "key">("password");
  const [secret, setSecret] = useState("");
  const [keys, setKeys] = useState<HostKey[] | null>(null);
  const [fingerprint, setFingerprint] = useState("");
  const [confirmed, setConfirmed] = useState(false);
  const [looking, setLooking] = useState(false);
  const [problem, setProblem] = useState<string | null>(null);

  const portNumber = Number.parseInt(port, 10) || 0;
  const lookUp = async () => {
    setLooking(true);
    setProblem(null);
    setKeys(null);
    setFingerprint("");
    setConfirmed(false);
    try {
      const found = await lookUpHostKeys(api, host.trim(), portNumber);
      setKeys(found.keys ?? []);
      setFingerprint(found.keys?.[0]?.fingerprint ?? "");
    } catch (error) {
      setProblem(errorMessage(intl, error));
    } finally {
      setLooking(false);
    }
  };

  const submit = (event: FormEvent) => {
    event.preventDefault();
    const title =
      name.trim() || intl.formatMessage(m("migration.detail.from"), { host: host.trim() });
    const spec: MigrationSpec = {
      name: title,
      source,
      settings: {
        ssh: {
          host: host.trim(),
          user: user.trim() || "root",
          hostKey: fingerprint,
          ...(portNumber > 0 ? { port: portNumber } : {}),
        },
      },
    };
    const secrets = { [auth === "key" ? "settings.ssh.key" : "settings.ssh.password"]: secret };
    change.start(
      {
        title: intl.formatMessage(m("migration.new.change"), { name: title }),
        secrets: true,
        onApplied: (cs) => {
          const id = cs.changes?.[0]?.id;
          if (id) {
            void navigate({ to: migrationPath(id) });
          }
        },
      },
      (options) =>
        createResource(api, kind, { spec, scope: { level: "server" }, secrets }, options),
    );
  };

  const ready = host.trim() !== "" && secret !== "" && fingerprint !== "" && confirmed;
  return (
    <div className="mx-auto flex max-w-3xl flex-col gap-6">
      <header className="flex flex-col gap-1">
        <h1 className="font-semibold text-2xl">{intl.formatMessage(m("migration.new.title"))}</h1>
        <p className="max-w-prose text-muted-foreground">
          {intl.formatMessage(m("migration.new.description"))}
        </p>
      </header>
      <form className="flex flex-col gap-6" onSubmit={submit}>
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("migration.new.source"))}</CardTitle>
          </CardHeader>
          <CardContent>
            <RadioGroup
              value={source}
              onValueChange={setSource}
              aria-label={intl.formatMessage(m("migration.new.source"))}
            >
              {(sources.data?.sources ?? []).map((s) => {
                const text = sourceText(s);
                return (
                  <div key={s.name} className="flex items-start gap-3">
                    <RadioGroupItem value={s.name} id={`${ids}-${s.name}`} className="mt-1" />
                    <Label
                      htmlFor={`${ids}-${s.name}`}
                      className="flex flex-col items-start gap-0.5"
                    >
                      <span className="font-medium">{text.title}</span>
                      <span className="font-normal text-muted-foreground text-sm">
                        {text.description}
                      </span>
                    </Label>
                  </div>
                );
              })}
            </RadioGroup>
          </CardContent>
        </Card>
        <Card>
          <CardContent className="flex flex-col gap-4 pt-6">
            <Field label={intl.formatMessage(m("migration.new.name"))}>
              <Input
                value={name}
                onChange={(e) => setName(e.target.value)}
                placeholder={intl.formatMessage(m("migration.new.namePlaceholder"))}
              />
            </Field>
            <div className="grid gap-4 sm:grid-cols-[1fr_8rem]">
              <Field
                label={intl.formatMessage(m("migration.new.host"))}
                description={intl.formatMessage(m("migration.new.hostDescription"))}
                required
              >
                <Input
                  value={host}
                  onChange={(e) => setHost(e.target.value)}
                  autoComplete="off"
                  spellCheck={false}
                />
              </Field>
              <Field label={intl.formatMessage(m("migration.new.port"))}>
                <Input
                  value={port}
                  onChange={(e) => setPort(e.target.value)}
                  inputMode="numeric"
                  placeholder="22"
                />
              </Field>
            </div>
            <Field
              label={intl.formatMessage(m("migration.new.user"))}
              description={intl.formatMessage(m("migration.new.userDescription"))}
            >
              <Input
                value={user}
                onChange={(e) => setUser(e.target.value)}
                autoComplete="off"
                spellCheck={false}
              />
            </Field>
            <fieldset className="flex flex-col gap-2">
              <legend className="font-medium text-sm">
                {intl.formatMessage(m("migration.new.auth"))}
              </legend>
              <RadioGroup
                value={auth}
                onValueChange={(v) => setAuth(v === "key" ? "key" : "password")}
                className="flex gap-6"
              >
                {(["password", "key"] as const).map((a) => (
                  <div key={a} className="flex items-center gap-2">
                    <RadioGroupItem value={a} id={`${ids}-auth-${a}`} />
                    <Label htmlFor={`${ids}-auth-${a}`}>
                      {intl.formatMessage(
                        a === "key" ? m("migration.new.key") : m("migration.new.password"),
                      )}
                    </Label>
                  </div>
                ))}
              </RadioGroup>
            </fieldset>
            {auth === "key" ? (
              <Field
                label={intl.formatMessage(m("migration.new.key"))}
                description={intl.formatMessage(m("migration.new.keyDescription"))}
                required
              >
                <Textarea
                  value={secret}
                  onChange={(e) => setSecret(e.target.value)}
                  rows={6}
                  className="font-mono"
                  spellCheck={false}
                />
              </Field>
            ) : (
              <Field label={intl.formatMessage(m("migration.new.password"))} required>
                <Input
                  type="password"
                  value={secret}
                  onChange={(e) => setSecret(e.target.value)}
                  autoComplete="new-password"
                />
              </Field>
            )}
          </CardContent>
        </Card>
        <Card>
          <CardHeader>
            <CardTitle>{intl.formatMessage(m("migration.new.keys"))}</CardTitle>
          </CardHeader>
          <CardContent className="flex flex-col gap-4">
            <p className="text-muted-foreground text-sm">
              {intl.formatMessage(m("migration.new.keysDescription"))}
            </p>
            <Button
              type="button"
              variant="outline"
              className="self-start"
              disabled={host.trim() === "" || looking}
              onClick={lookUp}
            >
              <KeyRound aria-hidden="true" />
              {intl.formatMessage(m("migration.new.lookUp"))}
            </Button>
            {problem ? <Alert tone="danger">{problem}</Alert> : null}
            {keys && keys.length === 0 ? (
              <Alert tone="warning">{intl.formatMessage(m("migration.new.noKeys"))}</Alert>
            ) : null}
            {keys && keys.length > 0 ? (
              <RadioGroup
                value={fingerprint}
                onValueChange={setFingerprint}
                aria-label={intl.formatMessage(m("migration.new.keys"))}
              >
                {keys.map((k) => (
                  <div key={k.fingerprint} className="flex items-center gap-3">
                    <RadioGroupItem value={k.fingerprint} id={`${ids}-${k.fingerprint}`} />
                    <Label htmlFor={`${ids}-${k.fingerprint}`} className="flex flex-wrap gap-2">
                      <span>{k.type}</span>
                      <code className="break-all font-mono text-sm">{k.fingerprint}</code>
                    </Label>
                  </div>
                ))}
              </RadioGroup>
            ) : null}
            {fingerprint ? (
              <div className="flex items-center gap-2">
                <Checkbox
                  id={`${ids}-confirm`}
                  checked={confirmed}
                  onCheckedChange={(v) => setConfirmed(v === true)}
                />
                <Label htmlFor={`${ids}-confirm`}>
                  {intl.formatMessage(m("migration.new.confirm"))}
                </Label>
              </div>
            ) : null}
          </CardContent>
        </Card>
        <div className="flex justify-end">
          <Button type="submit" disabled={!ready || change.busy}>
            {intl.formatMessage(m("migration.new.create"))}
          </Button>
        </div>
      </form>
      {change.dialog}
    </div>
  );
}

export default function NewMigrationScreen() {
  return <MigrationScreen>{(kind) => <NewMigration kind={kind} />}</MigrationScreen>;
}
